#ifndef nexterm_erase_ios_h
#define nexterm_erase_ios_h

// Deletes every Keychain item this app can reach. Returns 0, or the OSStatus of the first failure.
int nx_keychain_delete_all(void);

// Removes the notifications the app posted or scheduled.
void nx_notifications_delete_all(void);

#endif
