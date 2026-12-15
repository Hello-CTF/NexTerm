// Package inference runs AstrLink's privacy engine in-process: a Go port of the
// AstrLink privacy worker that executes the downloaded ONNX model with the
// pure-Go gomlx backend, so no native runtime library is shipped.
package inference

import (
	"context"
	"github.com/Hello-CTF/NexTerm/internal/msg"
	"math"
	"unicode/utf8"
)

const MinimumScore float32 = 0.8

type Span struct {
	Start int     `json:"start"`
	End   int     `json:"end"`
	Label string  `json:"label"`
	Score float32 `json:"score"`
}

var ErrClosed = msg.New("The local privacy inference engine is closed")
var ErrTokenLimit = msg.New("The text for privacy detection exceeds the 131072-token limit")
var errModelIncompatible = msg.New("The privacy model format, files, or operators are incompatible with the local privacy engine")

func validateSpans(ctx context.Context, text string, spans []Span) ([]Span, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	accepted := make([]Span, 0, len(spans))
	for _, span := range spans {
		if span.Start < 0 || span.End <= span.Start || span.End > len(text) || !utf8.RuneStart(text[span.Start]) || (span.End < len(text) && !utf8.RuneStart(text[span.End])) || math.IsNaN(float64(span.Score)) || math.IsInf(float64(span.Score), 0) || span.Score < 0 || span.Score > 1 {
			return nil, msg.New("The privacy model returned an invalid span")
		}
		if !canonicalKind(span.Label) {
			return nil, msg.New("The privacy model returned an unknown label")
		}
		if span.Score >= MinimumScore {
			accepted = append(accepted, span)
		}
	}
	return accepted, nil
}
