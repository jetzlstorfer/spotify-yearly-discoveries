package main

import (
	"bytes"
	"testing"
)

func TestFunctionStateEncryptionRoundTrip(t *testing.T) {
	store := &functionStateStore{encryptionKey: bytes.Repeat([]byte{0x42}, 32)}
	plaintext := []byte(`{"session":"private"}`)

	sealed, err := store.seal(plaintext)
	if err != nil {
		t.Fatalf("seal state: %v", err)
	}
	if bytes.Contains(sealed, plaintext) {
		t.Fatal("sealed state contains the plaintext")
	}

	got, err := store.unseal(sealed)
	if err != nil {
		t.Fatalf("unseal state: %v", err)
	}
	if !bytes.Equal(got, plaintext) {
		t.Fatalf("unsealed state = %q, want %q", got, plaintext)
	}
}

func TestFunctionStateEncryptionRejectsTamperedAndTruncatedData(t *testing.T) {
	store := &functionStateStore{encryptionKey: bytes.Repeat([]byte{0x24}, 32)}
	sealed, err := store.seal([]byte("sensitive"))
	if err != nil {
		t.Fatalf("seal state: %v", err)
	}

	tampered := bytes.Clone(sealed)
	tampered[len(tampered)-1] ^= 0xff
	if _, err := store.unseal(tampered); err == nil {
		t.Fatal("unseal accepted tampered state")
	}
	if _, err := store.unseal([]byte{1, 2, 3}); err == nil {
		t.Fatal("unseal accepted truncated state")
	}
}
