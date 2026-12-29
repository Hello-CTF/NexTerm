// Presents the iOS share sheet (UIActivityViewController) for a downloaded file; called from share_ios.go via cgo.
#import <Foundation/Foundation.h>
#import <UIKit/UIKit.h>

#include "share_ios.h"

static UIViewController *nxSharePresenter(void) {
    UIWindowScene *fallbackScene = nil;
    for (UIScene *scene in UIApplication.sharedApplication.connectedScenes) {
        if (![scene isKindOfClass:[UIWindowScene class]]) continue;
        UIWindowScene *windowScene = (UIWindowScene *)scene;
        if (windowScene.activationState == UISceneActivationStateForegroundActive) {
            for (UIWindow *window in windowScene.windows) {
                if (!window.isKeyWindow) continue;
                UIViewController *top = window.rootViewController;
                while (top.presentedViewController && !top.presentedViewController.isBeingDismissed) {
                    top = top.presentedViewController;
                }
                if (top) return top;
            }
        }
        if (!fallbackScene) fallbackScene = windowScene;
    }
    if (fallbackScene) {
        for (UIWindow *window in fallbackScene.windows) {
            if (!window.isKeyWindow) continue;
            UIViewController *top = window.rootViewController;
            while (top.presentedViewController && !top.presentedViewController.isBeingDismissed) {
                top = top.presentedViewController;
            }
            if (top) return top;
        }
    }
    return nil;
}

static BOOL nxPresentShare(NSString *path) {
    BOOL isDir = NO;
    if (![NSFileManager.defaultManager fileExistsAtPath:path isDirectory:&isDir] || isDir) {
        return NO;
    }
    UIViewController *presenter = nxSharePresenter();
    if (!presenter || !presenter.view) {
        return NO;
    }
    NSURL *fileURL = [NSURL fileURLWithPath:path];
    UIActivityViewController *activity = [[UIActivityViewController alloc] initWithActivityItems:@[ fileURL ] applicationActivities:nil];
    UIPopoverPresentationController *popover = activity.popoverPresentationController;
    if (popover) {
        popover.sourceView = presenter.view;
        popover.sourceRect = CGRectMake(CGRectGetMidX(presenter.view.bounds), CGRectGetMidY(presenter.view.bounds), 1, 1);
        popover.permittedArrowDirections = 0;
    }
    [presenter presentViewController:activity animated:YES completion:nil];
    return YES;
}

bool nx_share_file(const char *cpath) {
    if (!cpath || cpath[0] == '\0') return false;
    NSString *path = [NSString stringWithUTF8String:cpath];
    if (!path || path.length == 0) return false;
    __block BOOL presented = NO;
    if ([NSThread isMainThread]) {
        presented = nxPresentShare(path);
    } else {
        dispatch_sync(dispatch_get_main_queue(), ^{
            presented = nxPresentShare(path);
        });
    }
    return presented == YES;
}
