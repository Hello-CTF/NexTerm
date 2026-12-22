//go:build !ios

package biometric

// EraseSecureItems deletes the unlock material. On Android the app itself removes every Keystore key and preference file
// when it erases its data (WailsErase.java).
func EraseSecureItems() error {
	return Disable()
}
