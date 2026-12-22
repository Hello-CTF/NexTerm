// Command helper-bundle packs the nine standalone SSH helpers into the blob the mobile apps embed:
//
//	go run ./scripts/helper-bundle OUTPUT VERSION COMMIT HELPER...
//
// scripts/lib/mobile-helpers.mjs checks the helpers against their manifests before calling it.
package main

import (
	"fmt"
	"io"
	"os"
	"path/filepath"

	"github.com/Hello-CTF/NexTerm/internal/atomicfile"
	"github.com/Hello-CTF/NexTerm/internal/helperbundle"
)

func main() {
	if err := run(os.Args[1:]); err != nil {
		fmt.Fprintf(os.Stderr, "helper-bundle: %v\n", err)
		os.Exit(1)
	}
}

func run(args []string) error {
	if len(args) < 4 {
		return fmt.Errorf("usage: go run ./scripts/helper-bundle OUTPUT VERSION COMMIT HELPER...")
	}
	helpers := map[string][]byte{}
	for _, file := range args[3:] {
		content, err := os.ReadFile(file)
		if err != nil {
			return err
		}
		helpers[filepath.Base(file)] = content
	}
	return atomicfile.Write(args[0], 0o644, func(w io.Writer) error {
		return helperbundle.Write(w, args[1], args[2], helpers)
	})
}
