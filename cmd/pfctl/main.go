// Command pfctl is the PipelineForge command-line interface.
package main

import (
	"os"

	"pipelineforge/internal/cli"
)

func main() { os.Exit(cli.Main(os.Args[1:], os.Stdout, os.Stderr)) }
