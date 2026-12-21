package shellenv

import "testing"

func TestMergeWindowsPATHKeepsProcessOrderAndAddsRegistryEntries(t *testing.T) {
	process := `C:\Windows\system32;C:\Tools\;relative\bin;;%MISSING%\bin;C:\Windows\System32`
	system := `c:\windows\system32;C:\Program Files\Amazon\AWSCLIV2\`
	user := `"C:\Users\me\AppData\Local\Microsoft\WinGet\Links";c:\tools;\\server\share\bin`
	got := mergeWindowsPATH(process, system, user)
	want := `C:\Windows\system32;C:\Tools\;C:\Program Files\Amazon\AWSCLIV2\;C:\Users\me\AppData\Local\Microsoft\WinGet\Links;\\server\share\bin`
	if got != want {
		t.Fatalf("mergeWindowsPATH = %q, want %q", got, want)
	}
	if got := mergeWindowsPATH("", "", `D:/bin`); got != `D:/bin` {
		t.Fatalf("mergeWindowsPATH = %q", got)
	}
}
