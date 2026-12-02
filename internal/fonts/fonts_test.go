package fonts

import "testing"

func TestRegister(t *testing.T) {
	n := 0
	if err := Register(func(b []byte, fam string) error {
		if fam != Family || len(b) < 100000 {
			t.Errorf("bad face %q %d", fam, len(b))
		}
		n++
		return nil
	}); err != nil || n != 4 {
		t.Fatalf("err=%v n=%d", err, n)
	}
}
