// Deletes the Keychain items and notifications of the app when its local data is erased; called from erase_ios.go via cgo.
#import <Foundation/Foundation.h>
#import <Security/Security.h>
#import <UserNotifications/UserNotifications.h>

#include "erase_ios.h"

// The query names no service or account, so items added by later versions go too. The app has no shared Keychain access
// group: a query without one still reaches only the items of this app.
int nx_keychain_delete_all(void) {
    CFTypeRef classes[] = {
        kSecClassGenericPassword, kSecClassInternetPassword, kSecClassKey, kSecClassCertificate, kSecClassIdentity,
    };
    int failure = 0;
    for (size_t i = 0; i < sizeof(classes) / sizeof(classes[0]); i++) {
        OSStatus status = SecItemDelete((__bridge CFDictionaryRef)@{(__bridge id)kSecClass: (__bridge id)classes[i]});
        // A build without entitlements (an unsigned simulator build) has no Keychain, so it holds nothing to delete.
        if (status == errSecSuccess || status == errSecItemNotFound || status == errSecMissingEntitlement) continue;
        if (failure == 0) failure = (int)status;
    }
    return failure;
}

// Notifications name hosts and tabs, and they stay in the notification centre after the app is gone.
void nx_notifications_delete_all(void) {
    UNUserNotificationCenter *center = [UNUserNotificationCenter currentNotificationCenter];
    [center removeAllPendingNotificationRequests];
    [center removeAllDeliveredNotifications];
}
