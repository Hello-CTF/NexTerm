package keyframe

import (
	"reflect"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
)

func paramValues(p params) []int {
	values := make([]int, p.len())
	for i := range values {
		values[i] = p.at(i)
	}
	return values
}

func TestToParamsDefaultsInlineGrowthAndSubparameters(t *testing.T) {
	empty := toParams(nil)
	if !reflect.DeepEqual(paramValues(empty), []int{0}) || empty.subs != nil {
		t.Fatalf("empty params = %+v, want vals [0] and nil subs", empty)
	}
	if empty.at(0) != 0 || empty.at(3) != 0 || empty.or1(0) != 1 {
		t.Fatalf("empty defaults: at(0)=%d at(3)=%d or1(0)=%d", empty.at(0), empty.at(3), empty.or1(0))
	}

	many := make(ansi.Params, 12)
	wantMany := make([]int, 12)
	for i := range many {
		many[i] = ansi.Param(ansi.Parameter(i+1, false))
		wantMany[i] = i + 1
	}
	grown := toParams(many)
	if !reflect.DeepEqual(paramValues(grown), wantMany) || grown.subs != nil {
		t.Fatalf("grown params = %+v, want vals %v and nil subs", grown, wantMany)
	}

	raw := ansi.Params{
		ansi.Param(ansi.Parameter(38, true)),
		ansi.Param(ansi.Parameter(2, true)),
		ansi.Param(ansi.Parameter(parser.MissingParam, true)),
		ansi.Param(ansi.Parameter(10, true)),
		ansi.Param(ansi.Parameter(20, true)),
		ansi.Param(ansi.Parameter(30, false)),
		ansi.Param(ansi.Parameter(4, true)),
		ansi.Param(ansi.Parameter(3, false)),
		ansi.Param(ansi.Parameter(parser.MissingParam, false)),
	}
	got := toParams(raw)
	if !reflect.DeepEqual(paramValues(got), []int{38, 4, 0}) {
		t.Fatalf("vals = %v, want [38 4 0]", paramValues(got))
	}
	wantSubs := map[int][]int{0: {2, -1, 10, 20, 30}, 1: {3}}
	if !reflect.DeepEqual(got.subs, wantSubs) {
		t.Fatalf("subs = %v, want %v", got.subs, wantSubs)
	}
}

func TestToParamsWithoutSubparametersDoesNotAllocate(t *testing.T) {
	raw := ansi.Params{
		ansi.Param(ansi.Parameter(1, false)),
		ansi.Param(ansi.Parameter(38, false)),
		ansi.Param(ansi.Parameter(5, false)),
		ansi.Param(ansi.Parameter(196, false)),
	}
	if allocs := testing.AllocsPerRun(100, func() {
		out := toParams(raw)
		if out.subs != nil {
			t.Fatal("subs map must stay nil without sub-parameters")
		}
	}); allocs != 0 {
		t.Fatalf("toParams allocated %.1f objects per CSI, want zero", allocs)
	}
}
