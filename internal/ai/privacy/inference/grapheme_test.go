package inference

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"maps"
	"strings"
	"testing"
	"unicode/utf8"
)

// The golden values below were computed with a port of unicode-segmentation 1.13.3 (Unicode 17), the crate the
// model's tokenizer was built with. The model knows its characters by these clusters, so a library update that moves
// a boundary, for example to a newer Unicode version, must not pass unnoticed.

// graphemeProbes put the character X beside a character of every class that the rules tell apart.
var graphemeProbes = []string{
	"Xa", "aX", "ᄀX", "가X", "각X", "Xᅡ", "Xᆨ", "\U0001F1E6X", "\U0001F44D\u200dX", "X\u200d\U0001F44D",
	"\U0001F44DX\u200d\U0001F44D", "क\u094dX", "X\u094dक", "कX\u094dक", "\rX", "X\n",
}

func graphemeBreaks(text string) string {
	var out strings.Builder
	forEachGrapheme(text, func(cluster string) bool {
		fmt.Fprintf(&out, "%d ", utf8.RuneCountInString(cluster))
		return true
	})
	return strings.TrimSpace(out.String())
}

func TestGraphemeClassesOfAllCharacters(t *testing.T) {
	hash := sha256.New()
	counts := map[string]int{}
	var record [6]byte
	for r := rune(0); r <= utf8.MaxRune; r++ {
		if !utf8.ValidRune(r) {
			continue
		}
		var signature uint64
		for index, probe := range graphemeProbes {
			text := strings.Replace(probe, "X", string(r), 1)
			clusters := 0
			forEachGrapheme(text, func(string) bool { clusters++; return true })
			signature |= uint64(clusters-1) << (2 * index)
		}
		binary.BigEndian.PutUint16(record[:], uint16(r>>16))
		binary.BigEndian.PutUint16(record[2:], uint16(r))
		hash.Write(record[:4])
		binary.BigEndian.PutUint32(record[:], uint32(signature))
		hash.Write(record[:4])
		counts[fmt.Sprintf("%08x", signature)]++
	}
	got := hex.EncodeToString(hash.Sum(nil))
	if got != goldenGraphemeClasses || !maps.Equal(counts, goldenGraphemeCounts) {
		t.Errorf("clusters of single characters changed: hash %s, characters per behaviour %v", got, counts)
	}
}

func TestGraphemeClustersOfSequences(t *testing.T) {
	// One character of each class; every sequence of three, and two of them after a pair that carries state.
	classes := []string{"a", "\r", "\n", "\x00", "\u0301", "\u200d", "\U0001F1E6", "\u0600", "\u0903", "ᄀ", "ᅡ", "ᆨ", "가", "각", "©", "क", "\u094d", "\U0001F3FD"}
	hash := sha256.New()
	for _, first := range append(classes, "\U0001F1E6\U0001F1E7", "©\u200d", "क\u094d", "©\u0301", "क\u0301") {
		for _, second := range classes {
			for _, third := range classes {
				fmt.Fprintln(hash, graphemeBreaks(first+second+third))
			}
		}
	}
	if got := hex.EncodeToString(hash.Sum(nil)); got != goldenGraphemeSequences {
		t.Errorf("clusters of sequences changed: hash %s", got)
	}
}

const (
	goldenGraphemeClasses   = "21301c22c91f06d498d23c9cb5385a0baef77b0b0a6d6e267db77d33a42ebf67"
	goldenGraphemeSequences = "85cd0f54a7921f5cd49b9ac654bb618c0e034c7d5a3ed4c042bb6a9bb602252f"
)

// goldenGraphemeCounts holds the number of characters per behaviour beside the probes, to tell what moved.
var goldenGraphemeCounts = map[string]int{
	"1e795555": 1, "4e795555": 1, "51041401": 2236, "51141401": 1, "54255555": 911, "55041401": 1,
	"55141401": 381, "59505555": 2848, "59651555": 26, "59654105": 100, "59654145": 399, "59654154": 27,
	"59654415": 137, "59654545": 10773, "59655145": 125, "59655555": 1090204, "5e795555": 3893,
}
