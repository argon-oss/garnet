// Command garnet is the agent workflow router CLI over a git-backed JSON
// task store.
package main

import (
	"os"

	"github.com/argon-oss/garnet/internal/cli"
)

func main() {
	os.Exit(cli.New().Run(os.Args[1:]))
}
