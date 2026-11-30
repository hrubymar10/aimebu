// Command releasepack writes a release archive deterministically, so no host
// metadata can enter it. scripts/release-build.sh calls it in place of the
// previous `tar -czf` step, which on macOS let bsdtar add AppleDouble
// `._aimebu` entries for a staged binary carrying extended attributes.
//
// usage: go run ./scripts/releasepack <archive.tar.gz> <source-file>
//
// The archive holds exactly one regular entry named aimebu with mode 0755,
// uid and gid 0, empty owner names, and the Unix epoch as modification time.
package main

import (
	"fmt"
	"os"

	"github.com/hrubymar10/aimebu/v2/internal/releasearchive"
)

func main() {
	if len(os.Args) != 3 {
		fmt.Fprintln(os.Stderr, "usage: releasepack <archive.tar.gz> <source-file>")
		os.Exit(2)
	}
	files := []releasearchive.File{{Name: "aimebu", Source: os.Args[2], Mode: 0o755}}
	if err := releasearchive.Write(os.Args[1], files); err != nil {
		fmt.Fprintln(os.Stderr, "releasepack:", err)
		os.Exit(1)
	}
}
