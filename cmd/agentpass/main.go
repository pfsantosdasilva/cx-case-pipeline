// Command agentpass reads a password from stdin and prints its PBKDF2 hash.
// It prints nothing else, so `make agent-password` can pipe it to SSM.
package main

import (
	"bufio"
	"fmt"
	"os"
	"strings"

	"github.com/PaulinhoEletron/cx-case-pipeline/internal/agentauth"
)

func main() {
	line, err := bufio.NewReader(os.Stdin).ReadString('\n')
	if err != nil && line == "" {
		fmt.Fprintln(os.Stderr, "agentpass: no password on stdin")
		os.Exit(1)
	}
	hash, err := agentauth.Hash(strings.TrimRight(line, "\r\n"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "agentpass:", err)
		os.Exit(1)
	}
	fmt.Print(hash)
}
