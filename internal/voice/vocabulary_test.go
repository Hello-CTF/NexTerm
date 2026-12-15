package voice

import (
	"strings"
	"testing"
)

func TestNormalizeHotwords(t *testing.T) {
	got := NormalizeHotwords([]string{"  kubectl ", "", "Kubectl", "NexTerm\n", "持久终端", "\x1b[31mred"})
	want := []string{"kubectl", "NexTerm", "持久终端", "[31mred"}
	if strings.Join(got, "|") != strings.Join(want, "|") {
		t.Fatalf("hotwords = %q", got)
	}
	many := make([]string, 100)
	for i := range many {
		many[i] = strings.Repeat("x", i%7+1) + string(rune('a'+i%26)) + strings.Repeat("y", i/26)
	}
	if n := len(NormalizeHotwords(many)); n != MaxHotwords {
		t.Fatalf("kept %d terms", n)
	}
	long := make([]string, 60)
	for i := range long {
		long[i] = strings.Repeat(string(rune('a'+i%26)), 50) + strings.Repeat("z", i/26)
	}
	total := 0
	for _, term := range NormalizeHotwords(long) {
		total += len([]rune(term))
	}
	if total > MaxHotwordRunes || total < MaxHotwordRunes-60 {
		t.Fatalf("total runes = %d", total)
	}
}

func TestNormalizeCorrections(t *testing.T) {
	got := NormalizeCorrections([]Correction{{" cube cuttle ", "kubectl"}, {"", "x"}, {"Cube Cuttle", "other"}, {"same", "same"}, {"耐克斯", "NexTerm"}})
	if len(got) != 2 || got[0] != (Correction{"cube cuttle", "kubectl"}) || got[1] != (Correction{"耐克斯", "NexTerm"}) {
		t.Fatalf("corrections = %+v", got)
	}
	many := make([]Correction, 150)
	for i := range many {
		many[i] = Correction{From: strings.Repeat("w", i+1), To: "x"}
	}
	if n := len(NormalizeCorrections(many)); n != MaxCorrections {
		t.Fatalf("kept %d corrections", n)
	}
}

func TestApplyCorrections(t *testing.T) {
	corrections := []Correction{
		{"cube cuttle", "kubectl"},
		{"git", "Git"},
		{"耐克斯", "NexTerm"},
		{"main", "main-branch"},
		{"main branch", "trunk"},
	}
	cases := map[string]string{
		"Cube Cuttle get pods":           "kubectl get pods",
		"run cube cuttles":               "run cube cuttles",
		"use git, not digit or gitlab":   "use Git, not digit or gitlab",
		"打开耐克斯终端":                        "打开NexTerm终端",
		"merge into main branch today":   "merge into trunk today",
		"main":                           "main-branch",
		"no corrections apply here":      "no corrections apply here",
		"耐克斯和耐克斯":                        "NexTerm和NexTerm",
		"git git":                        "Git Git",
		"pull from MAIN, then push git.": "pull from main-branch, then push Git.",
	}
	for input, want := range cases {
		if got := ApplyCorrections(input, corrections); got != want {
			t.Errorf("ApplyCorrections(%q) = %q, want %q", input, got, want)
		}
	}
	// A replacement is not corrected again.
	if got := ApplyCorrections("a b", []Correction{{"a", "b"}, {"b", "c"}}); got != "b c" {
		t.Fatalf("chained = %q", got)
	}
}

func TestHotwordEcho(t *testing.T) {
	hotwords := []string{"NexTerm", "kubectl", "持久终端", "临时终端"}
	echoes := []string{
		"NexTerm kubectl 持久终端 临时终端",
		"NexTerm, kubectl, 持久终端.",
		"持久终端临时终端NexTerm",
	}
	for _, text := range echoes {
		if !HotwordEcho(text, hotwords) {
			t.Errorf("echo not detected: %q", text)
		}
	}
	speech := []string{
		"打开 NexTerm 看一下",
		"kubectl get pods",
		"在持久终端里运行 kubectl",
		"NexTermkubectl is not two words but a typo",
		"NexTerm, kubectl.",
		"kubectl 持久终端。帮我看一下日志",
		"帮我看一下日志 持久终端，临时终端",
		"",
	}
	for _, text := range speech {
		if HotwordEcho(text, hotwords) {
			t.Errorf("speech taken for an echo: %q", text)
		}
	}
	// Speech that names several terms among other words is not an echo, at the start or at the end.
	kube := []string{"Kubernetes", "Helm", "kubectl", "apply"}
	for _, text := range []string{"Kubernetes Helm chart is broken, please fix it", "please run kubectl apply"} {
		if HotwordEcho(text, kube) {
			t.Errorf("speech taken for an echo: %q", text)
		}
	}
	if !HotwordEcho("Kubernetes, Helm, kubectl, apply.", kube) {
		t.Error("a read-back of the whole list was kept")
	}
	// A two-term list read back is an echo; one of its terms alone is not.
	if !HotwordEcho("git status，然后提交", []string{"git status", "然后提交"}) || HotwordEcho("git status", []string{"git status", "然后提交"}) {
		t.Error("two-term list")
	}
	if HotwordEcho("NexTerm", []string{"NexTerm"}) {
		t.Fatal("a single term is the vocabulary working")
	}
}

func TestHotwordPrompt(t *testing.T) {
	if got := hotwordPrompt([]string{"a", "b", "c"}, 4); got != "a, b" {
		t.Fatalf("prompt = %q", got)
	}
}
