// Komenda flow prowadzi zadanie od planu do merge z Claude Code.
package main

import (
	"os"

	"github.com/prajpold/flow/internal/cli"
)

func main() { os.Exit(cli.Main()) }
