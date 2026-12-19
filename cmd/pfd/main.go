// Command pfd starts the PipelineForge API and web workspace on loopback.
// It is the same as "pfctl serve".
package main

import (
	"os"

	"pipelineforge/internal/cli"
)

func main() {
	args := []string{}
	rest := os.Args[1:]
	// Global flags stay in front of the command.
	for len(rest) > 0 && (rest[0] == "--data" || rest[0] == "--as") && len(rest) > 1 {
		args = append(args, rest[0], rest[1])
		rest = rest[2:]
	}
	args = append(args, "serve")
	os.Exit(cli.Main(append(args, rest...), os.Stdout, os.Stderr))
}
