package diagcapture

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/google/pprof/profile"
)

const maxProfileBytes = 256 << 20 // decompressed

// cleanProfile removes the folders that a Go profile names. The runtime lists the executable and every library with
// its full path, which on Windows and in a home folder holds the account name.
func cleanProfile(data []byte) (out []byte, err error) {
	defer func() {
		if r := recover(); r != nil {
			out, err = nil, fmt.Errorf("profile: %v", r)
		}
	}()
	if bytes.HasPrefix(data, []byte{0x1f, 0x8b}) {
		in, err := gzip.NewReader(bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		if data, err = io.ReadAll(io.LimitReader(in, maxProfileBytes+1)); err != nil {
			return nil, err
		}
		if len(data) > maxProfileBytes {
			return nil, errors.New("the profile is too large")
		}
	}
	// Not profile.Parse, which would also accept old text formats that no recording holds.
	p, err := profile.ParseUncompressed(data)
	if err != nil {
		return nil, err
	}
	for _, mapping := range p.Mapping {
		mapping.File = baseName(mapping.File)
		// On Windows the runtime uses the path and the time of the executable as its build id.
		if strings.ContainsAny(mapping.BuildID, `/\`) {
			mapping.BuildID = ""
		}
	}
	for _, function := range p.Function {
		function.Filename = sourceName(function.Filename)
		if strings.ContainsAny(function.Name, `\`) || strings.HasPrefix(function.Name, "/") {
			function.Name = baseName(function.Name)
		}
	}
	// Free text that the runtime does not fill in.
	p.Comments, p.DocURL, p.DropFrames, p.KeepFrames = nil, "", "", ""
	for _, sample := range p.Sample {
		// Labels are text of the program, and it has none to offer here.
		sample.Label = nil
	}
	if err := p.CheckValid(); err != nil {
		return nil, err
	}
	var cleaned bytes.Buffer
	if err := p.Write(&cleaned); err != nil {
		return nil, err
	}
	return cleaned.Bytes(), nil
}

func baseName(path string) string { return path[strings.LastIndexAny(path, `/\`)+1:] }

// sourceName keeps what a release build records (runtime/proc.go, github.com/x/y@v1/z.go). Any other build records
// where the source lay on the machine that built it; of that only the part below the module cache or the file stays.
func sourceName(file string) string {
	local := strings.HasPrefix(file, "/") || strings.Contains(file, `\`) || len(file) > 1 && file[1] == ':' ||
		slices.Contains(strings.Split(file, "/"), "..")
	if !local {
		return file
	}
	slashed := strings.ReplaceAll(file, `\`, "/")
	if _, module, ok := strings.Cut(slashed, "/pkg/mod/"); ok {
		return module
	}
	return baseName(slashed)
}
