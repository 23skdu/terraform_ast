package encryption

import (
	"bytes"
	"testing"
)

func FuzzDecryptRoundTrip(f *testing.F) {
	f.Add([]byte("terraform state payload"), "s3cr3t-pass", []byte("TFENC1short"))
	f.Add([]byte(""), "pw", []byte("not-magic-header-at-all-with-enough-length"))
	f.Add([]byte{0, 1, 2, 255}, "", []byte("TFENC11234567890123456123456789012ciphertext"))

	f.Fuzz(func(t *testing.T, plaintext []byte, password string, rawBlob []byte) {
		// Arbitrary blobs must never panic Decrypt.
		_, _ = Decrypt(rawBlob, password)

		if password == "" {
			if _, err := Encrypt(plaintext, password); err == nil {
				t.Fatal("expected Encrypt to reject empty password")
			}
			return
		}

		blob, err := Encrypt(plaintext, password)
		if err != nil {
			t.Fatalf("Encrypt failed: %v", err)
		}
		got, err := Decrypt(blob, password)
		if err != nil {
			t.Fatalf("Decrypt failed on freshly encrypted blob: %v", err)
		}
		if !bytes.Equal(got, plaintext) {
			t.Fatalf("round-trip mismatch: got %x, want %x", got, plaintext)
		}

		// Tampering with ciphertext must fail authentication.
		tampered := append([]byte(nil), blob...)
		tampered[len(tampered)-1] ^= 0x01
		if _, err := Decrypt(tampered, password); err == nil {
			t.Fatal("expected tampered ciphertext to fail authentication")
		}
	})
}
