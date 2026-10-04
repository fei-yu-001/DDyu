package cli

import (
	"errors"
	"io"
	"os"
	"testing"
	"time"

	"github.com/chenyme/grok2api/backend/internal/pkg/neterror"
)

// TestMain disables the first-output grace so the existing idle tests keep
// their millisecond deadlines; grace behavior is covered explicitly below.
func TestMain(m *testing.M) {
	buildFirstOutputGrace = 0
	os.Exit(m.Run())
}

// silentThenDelta emits a lifecycle event and an empty reasoning item, stays
// silent for `silence`, then emits one text delta and EOF.
func silentThenDelta(silence time.Duration) io.ReadCloser {
	reader, writer := io.Pipe()
	go func() {
		_, _ = writer.Write([]byte("data: {\"type\":\"response.created\"}\n\n" +
			"data: {\"type\":\"response.output_item.added\",\"item\":{\"id\":\"rs_1\",\"type\":\"reasoning\"}}\n\n"))
		time.Sleep(silence)
		_, _ = writer.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"29\"}\n\n"))
		_ = writer.Close()
	}()
	return reader
}

func TestBuildSemanticIdleGraceCoversSilentReasoning(t *testing.T) {
	body := wrapBuildSemanticIdleWithGrace(silentThenDelta(150*time.Millisecond), 50*time.Millisecond, time.Second)
	defer body.Close()
	if _, err := io.ReadAll(body); err != nil {
		t.Fatalf("silent reasoning inside the grace window was cut: %v", err)
	}
}

func TestBuildSemanticIdleGraceStillBoundsDeadStream(t *testing.T) {
	body := wrapBuildSemanticIdleWithGrace(silentThenDelta(time.Hour), 20*time.Millisecond, 100*time.Millisecond)
	defer body.Close()
	started := time.Now()
	_, err := io.ReadAll(body)
	if !errors.Is(err, neterror.ErrUpstreamStreamIdleTimeout) {
		t.Fatalf("dead stream err = %v, want idle timeout", err)
	}
	if elapsed := time.Since(started); elapsed < 80*time.Millisecond {
		t.Fatalf("empty reasoning item shrank the grace deadline to idle: %v", elapsed)
	}
}

func TestBuildSemanticIdleUsesIdleAfterFirstDelta(t *testing.T) {
	reader, writer := io.Pipe()
	go func() {
		_, _ = writer.Write([]byte("data: {\"type\":\"response.output_text.delta\",\"delta\":\"a\"}\n\n"))
		time.Sleep(time.Hour)
	}()
	defer writer.Close()
	body := wrapBuildSemanticIdleWithGrace(reader, 30*time.Millisecond, time.Hour)
	defer body.Close()
	started := time.Now()
	_, err := io.ReadAll(body)
	if !errors.Is(err, neterror.ErrUpstreamStreamIdleTimeout) {
		t.Fatalf("mid-stream stall err = %v, want idle timeout", err)
	}
	if elapsed := time.Since(started); elapsed > time.Second {
		t.Fatalf("mid-stream stall waited for the grace window: %v", elapsed)
	}
}
