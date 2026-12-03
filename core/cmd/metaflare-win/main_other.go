//go:build !windows

// Command metaflare is the Windows starter; on other systems run metaflared
// directly.
package main

import (
	"fmt"
	"os"
)

func main() {
	fmt.Fprintln(os.Stderr, "metaflare (Windows-Starter) läuft nur unter Windows. Unter Linux: metaflared")
	os.Exit(1)
}
