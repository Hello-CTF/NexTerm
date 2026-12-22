//go:build ios

package biometric

/*
#cgo LDFLAGS: -framework UserNotifications
#include "erase_ios.h"
*/
import "C"

import "github.com/Hello-CTF/NexTerm/internal/msg"

// EraseSecureItems deletes every Keychain item of the app, which would otherwise survive even an uninstall, and the
// notifications it posted.
func EraseSecureItems() error {
	C.nx_notifications_delete_all()
	if status := int(C.nx_keychain_delete_all()); status != 0 {
		return msg.Errorf("Failed to delete the unlock material (Keychain status %d)", status)
	}
	return nil
}
