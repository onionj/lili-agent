package password

import "testing"

func TestHashVerify(t *testing.T) {
	h1, err := Hash("correct horse")
	if err != nil {
		t.Fatal(err)
	}
	h2, _ := Hash("correct horse")
	if h1 == h2 {
		t.Error("same password must get a different salt")
	}
	if !Verify("correct horse", h1) || Verify("correct horsf", h1) {
		t.Error("verify is broken")
	}
	for _, bad := range []string{"", "5e884898da28047151d0e56f8dc6292773603d0d6aabbdd62a11ef721d1542d8", "pbkdf2-sha256$x$y$z", "pbkdf2-sha256$99999999$AA$AA"} {
		if Verify("password", bad) {
			t.Errorf("malformed hash %q matched", bad)
		}
	}
	if VerifyDummy("x") {
		t.Error("dummy must never match")
	}
}
