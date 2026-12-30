package core

import "testing"

func TestVault(t *testing.T) {
	v, err := NewVault("a-test-secret-key-that-is-long-enough")
	if err != nil {
		t.Fatal(err)
	}
	sealed := v.Seal("key 1", []byte("rahasia"))
	if plain, err := v.Open("key 1", sealed); err != nil || string(plain) != "rahasia" {
		t.Fatalf("Open = %q, %v", plain, err)
	}
	if _, err := v.Open("key 2", sealed); err == nil {
		t.Error("a value opened under another label")
	}
	other, _ := NewVault("another-test-secret-key-long-enough")
	if _, err := other.Open("key 1", sealed); err == nil {
		t.Error("a value opened with another SECRET_KEY")
	}
}
