package gateway

import "testing"

func TestQualityToolProbeCallsVerdict(t *testing.T) {
	cases := []struct {
		name        string
		feed        func(*qualityToolProbeCalls)
		wantName    string
		wantMatched bool
	}{
		{"no call", func(*qualityToolProbeCalls) {}, "", false},
		{"streamed args", func(c *qualityToolProbeCalls) {
			c.add(0, "read_file", "")
			c.add(0, "", `{"path":`)
			c.add(0, "", `"probe/secret.txt"}`)
		}, "read_file", true},
		{"dot-slash and backslash path", func(c *qualityToolProbeCalls) {
			c.add(0, "read_file", `{"path":".\\probe\\secret.txt"}`)
		}, "read_file", true},
		{"dot-slash path", func(c *qualityToolProbeCalls) {
			c.add(0, "read_file", `{"path":"./probe/secret.txt"}`)
		}, "read_file", true},
		{"wrong path", func(c *qualityToolProbeCalls) {
			c.add(0, "read_file", `{"path":"secret.txt"}`)
		}, "read_file", false},
		{"wrong tool", func(c *qualityToolProbeCalls) {
			c.add(0, "shell", `{"cmd":"cat probe/secret.txt"}`)
		}, "shell", false},
		{"second call matches", func(c *qualityToolProbeCalls) {
			c.add(0, "list_dir", `{}`)
			c.add(1, "read_file", `{"path":"probe/secret.txt"}`)
		}, "list_dir", true},
		{"broken json", func(c *qualityToolProbeCalls) {
			c.add(0, "read_file", `{"path":"probe/sec`)
		}, "read_file", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := qualityToolProbeCalls{}
			tc.feed(&calls)
			name, matched := calls.verdict()
			if name != tc.wantName || matched != tc.wantMatched {
				t.Fatalf("verdict() = (%q, %v), want (%q, %v)", name, matched, tc.wantName, tc.wantMatched)
			}
		})
	}
}
