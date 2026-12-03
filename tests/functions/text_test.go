package functions

import "testing"

type raw []byte

type name string

// Parameters that are []const u8 in Zig take a string or a []byte, of any
// type based on them, and can be mixed in one call.
func TestTextTypes(t *testing.T) {
	requireZig(t)
	text := "some text"
	want := Hash(text)
	for what, got := range map[string]uint64{
		"[]byte":        Hash([]byte(text)),
		"a []byte type": Hash(raw(text)),
		"a string type": Hash(name(text)),
		"a constant":    Hash("some text"),
	} {
		if got != want {
			t.Errorf("Hash of %s is %x, want %x", what, got, want)
		}
	}
	// Nothing is copied.
	bytes := []byte(text)
	if n := testing.AllocsPerRun(100, func() { Hash(bytes) }); n != 0 {
		t.Errorf("Hash of a []byte allocates %v times", n)
	}
	var none []byte
	if Hash(none) != Hash("") || Hash([]byte{}) != Hash("") {
		t.Error("a nil or empty []byte does not hash as an empty string")
	}
	out := make([]byte, 32)
	n, err := Join("a", []byte("b"), raw("c"), name("d"), out)
	if err != nil || string(out[:n]) != "abcd" {
		t.Errorf("Join = %q, %v", out[:n], err)
	}
	// The same memory, as text and as where the result goes.
	buf := []byte("xy______")
	n, err = Join(buf[:2], buf[:2], "", "", buf[2:])
	if err != nil || string(buf[:2+n]) != "xyxyxy" {
		t.Errorf("Join into its own text = %q, %v", buf[:2+n], err)
	}
}
