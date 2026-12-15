package update

import (
	"archive/tar"
	"context"
	"errors"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// errPayloadMissingExecutable lets callers name the archive that lacked the executable.
var errPayloadMissingExecutable = msg.New("The update package does not contain nexterm-desktop")

// installLinuxPayload stages the executable beside the current one and renames
// it into place, so a failed or canceled update leaves the old binary intact.
func installLinuxPayload(ctx context.Context, reader *tar.Reader, executable string) error {
	directory := filepath.Dir(executable)
	temporary, err := os.MkdirTemp(directory, ".nexterm-update-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(temporary) }()
	staged := filepath.Join(temporary, "nexterm-desktop")
	found := false
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		header, err := reader.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return err
		}
		if strings.TrimPrefix(header.Name, "./") != "usr/bin/nexterm-desktop" {
			continue
		}
		if header.Typeflag != tar.TypeReg {
			return msg.New("nexterm-desktop in the update package is not a regular file")
		}
		if header.Size < 0 || header.Size > 1<<30 {
			return msg.New("The update package has an invalid file path or size")
		}
		if found {
			return msg.New("The update package contains duplicate files")
		}
		output, err := os.OpenFile(staged, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0755)
		if err != nil {
			return err
		}
		_, copyErr := io.Copy(output, reader)
		syncErr := output.Sync()
		closeErr := output.Close()
		if err := errors.Join(copyErr, syncErr, closeErr); err != nil {
			return err
		}
		found = true
	}
	if !found {
		return errPayloadMissingExecutable
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return os.Rename(staged, executable)
}
