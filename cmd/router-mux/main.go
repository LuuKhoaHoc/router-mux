// router-mux: one local endpoint (OpenAI + Anthropic compatible) in front of many AI providers.
package main

import (
	"os"

	"github.com/LuuKhoaHoc/router-mux/internal/cli"
)

func main() { os.Exit(cli.Run(os.Args[1:], os.Stdout, os.Stderr)) }
