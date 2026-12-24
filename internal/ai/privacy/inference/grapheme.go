package inference

import "github.com/clipperhouse/uax29/v2/graphemes"

// forEachGrapheme yields each extended grapheme cluster (UAX #29) of s, which must be valid UTF-8, in order and
// stops when yield returns false. The clusters must be those of unicode-segmentation 1.13.3, which the tokenizer of
// the model was built with; grapheme_test.go holds the library to that.
func forEachGrapheme(s string, yield func(string) bool) {
	for clusters := graphemes.FromString(s); clusters.Next(); {
		if !yield(clusters.Value()) {
			return
		}
	}
}
