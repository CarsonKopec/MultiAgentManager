package sanitize

import "testing"

func TestTerminal(t *testing.T) {
	in := "a\x1b[31mb\x1b[0m\x1b]0;title\x07c\x1b]52;c;Zm9v\x1b\\d\re\x08f‮g\tz"
	got := Terminal(in)
	want := "abcdefg    z"
	if got != want {
		t.Fatalf("got %q want %q", got, want)
	}
	if OneLine("a\n\n b  c", 10) != "a b c" {
		t.Fatal("OneLine")
	}
	if OneLine("abcdefghij", 5) != "abcd…" {
		t.Fatal("truncate")
	}
}
