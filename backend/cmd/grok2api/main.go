package main

import (
	"fmt"
	"os"

	"github.com/chenyme/grok2api/backend/internal/cli"
)

func main() {
	if err := cli.Run(os.Args[1:]); err != nil {
		_, _ = fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
