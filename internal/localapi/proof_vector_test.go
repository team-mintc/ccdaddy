package localapi

import "testing"

// The macOS app computes the same proof in Swift (macos/CcdadKit, HealthProof)
// and its tests pin this exact vector. Changing the label or the construction
// here turns this red, which is the reminder that the Swift copy has to move
// with it: an app holding the old proof refuses every daemon as an imposter.
func TestProofVectorSharedWithTheMacApp(t *testing.T) {
	got := proof("0123456789abcdef", "00112233445566778899aabbccddeeff")
	if want := "044f1610a499af5a60960f8097b332bd7cbdf5008f58f895d6fd05fb5076106f"; got != want {
		t.Errorf("proof = %s, want %s (macos/CcdadKit pins the same vector)", got, want)
	}
}
