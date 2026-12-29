package signing

import (
	"bytes"
	"crypto/ed25519"
	"runtime"
	"testing"
)

func TestOpen(t *testing.T) {
	pub, key, _ := ed25519.GenerateKey(nil)
	otherPub, _, _ := ed25519.GenerateKey(nil)
	m := Manifest{AgentName, "1.2.3", runtime.GOOS, runtime.GOARCH, "00", 1}
	s, err := Sign(key, m)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Open(pub, s); err != nil || got != m {
		t.Fatalf("Open = %+v, %v", got, err)
	}
	if _, err := Open(otherPub, s); err == nil {
		t.Error("принята подпись чужим ключом")
	}
	if _, err := Open(nil, s); err == nil {
		t.Error("принята подпись без ключа")
	}
	tampered := Signed{bytes.Replace(s.Payload, []byte("1.2.3"), []byte("9.2.3"), 1), s.Signature}
	if _, err := Open(pub, tampered); err == nil {
		t.Error("принято изменённое описание")
	}
	m.OS = "plan9"
	s, _ = Sign(key, m)
	if _, err := Open(pub, s); err == nil {
		t.Error("принят релиз для другой ОС")
	}
}
