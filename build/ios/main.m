//go:build ios
// Bootstrap: the app and scene delegates come from the Go archive (WailsAppDelegate, WailsSceneDelegate); this file adds
// links, the screen cover and the fold report to them.
#import <UIKit/UIKit.h>
#import <WebKit/WebKit.h>
#import <objc/runtime.h>
#import <objc/message.h>
#include <stdio.h>
#include <stdbool.h>
#include <TargetConditionals.h>
#include <unistd.h>

// The iPhone Duo's fold. Its division region is active only while the device is partly folded; the page aligns split
// panes to it, as it does for the hinge of an Android foldable (src/app/foldPosture.ts). The API is new in the
// iOS 27.1 SDK; an older SDK builds an app that runs scaled on the Duo and never sees a fold. This file is compiled
// without ARC.
#if __has_include(<UIKit/UIViewReservedRegion.h>)
extern void iosEmitNativeEvent(const char* name, const char* json);

API_AVAILABLE(ios(27.1))
@interface NexTermFoldReporter : NSObject
// Not retained: the view owns the reporter.
@property (nonatomic, assign) UIView *view;
@property (nonatomic, retain) WKWebView *webView;
@property (nonatomic, copy) NSString *last;
@end

@implementation NexTermFoldReporter

- (instancetype)initWithView:(UIView *)view webView:(WKWebView *)webView {
    if ((self = [super init])) {
        _view = view;
        _webView = [webView retain];
        // The hinge moving does not always lay the view out again, so ask for it.
        // __block keeps the block from retaining the view, which owns the interaction.
        __block UIView *layoutView = view;
        [view addInteraction:[[[UIHingeInteraction alloc] initWithUpdateHandler:^(UIHingeInteraction *interaction, UIHingeInteractionUpdate *update) {
            [layoutView setNeedsLayout];
        }] autorelease]];
        [webView addObserver:self forKeyPath:@"loading" options:0 context:NULL];
    }
    return self;
}

- (void)dealloc {
    [_webView removeObserver:self forKeyPath:@"loading"];
    [_webView release];
    [_last release];
    [super dealloc];
}

- (void)observeValueForKeyPath:(NSString *)keyPath ofObject:(id)object change:(NSDictionary *)change context:(void *)context {
    // A new page has lost the last report.
    if (!self.webView.loading) [self reportAgain:YES];
}

- (NSString *)payload {
    for (UIViewReservedRegion *region in [self.view reservedRegionsOfKind:[UIViewReservedRegionKind divisionRegionKind]]) {
        if (!region.active) continue;
        CGRect frame = region.frame;
        CGSize size = self.view.bounds.size;
        BOOL vertical = frame.size.height > frame.size.width;
        double start = vertical ? CGRectGetMinX(frame) : CGRectGetMinY(frame);
        double end = vertical ? CGRectGetMaxX(frame) : CGRectGetMaxY(frame);
        if (end <= 0 || start >= (vertical ? size.width : size.height)) continue;
        // The WebView fills the view, so the view's points are the page's CSS pixels. The fold stays visible.
        return [NSString stringWithFormat:@"{\"separating\":true,\"orientation\":\"%@\",\"occluding\":false,\"start\":%.2f,\"end\":%.2f}",
                vertical ? @"vertical" : @"horizontal", start, end];
    }
    return @"{\"separating\":false}";
}

- (void)reportAgain:(BOOL)again {
    NSString *payload = [self payload];
    if (!again && [payload isEqualToString:self.last]) return;
    self.last = payload;
    // The page reads the variable when it starts listening after the event was sent.
    [self.webView evaluateJavaScript:[NSString stringWithFormat:@"window.__nextermFold = %@; undefined", payload] completionHandler:nil];
    iosEmitNativeEvent("common:fold", payload.UTF8String);
}

@end
#endif

static void nxReportFold(UIViewController *vc, UIView *webView) {
#if __has_include(<UIKit/UIViewReservedRegion.h>)
    if (@available(iOS 27.1, *)) {
        static char key;
        NexTermFoldReporter *reporter = objc_getAssociatedObject(vc.view, &key);
        if (!reporter || reporter.webView != webView) {
            if (![webView isKindOfClass:[WKWebView class]]) return;
            reporter = [[[NexTermFoldReporter alloc] initWithView:vc.view webView:(WKWebView *)webView] autorelease];
            objc_setAssociatedObject(vc.view, &key, reporter, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
        }
        [reporter reportAgain:NO];
    }
#endif
}

// While the page shows a secret, a plain view covers the window before the system takes its picture for the app switcher.
// iOS has no way to block a screenshot. The page says so over window.webkit.messageHandlers.nextermScreenCover
// (src/app/screenProtect.ts).
static BOOL nxCoverWanted = NO;

@interface NexTermScreenCover : NSObject <WKScriptMessageHandler>
@end

@implementation NexTermScreenCover
- (void)userContentController:(WKUserContentController *)controller didReceiveScriptMessage:(WKScriptMessage *)message {
    if (!message.frameInfo.mainFrame || ![message.body isKindOfClass:[NSNumber class]]) return;
    nxCoverWanted = [message.body boolValue];
}
@end

static void nxInstallScreenCover(UIView *webView) {
    static char key;
    if (![webView isKindOfClass:[WKWebView class]] || objc_getAssociatedObject(webView, &key)) return;
    objc_setAssociatedObject(webView, &key, @YES, OBJC_ASSOCIATION_RETAIN_NONATOMIC);
    // The controller keeps the handler.
    NexTermScreenCover *cover = [[[NexTermScreenCover alloc] init] autorelease];
    [((WKWebView *)webView).configuration.userContentController addScriptMessageHandler:cover name:@"nextermScreenCover"];
}

static const NSInteger nxCoverTag = 0x4E58;

static void nxCoverWindow(UIWindow *window) {
    if (!nxCoverWanted || !window || [window viewWithTag:nxCoverTag]) return;
    UIView *cover = [[[UIView alloc] initWithFrame:window.bounds] autorelease];
    cover.tag = nxCoverTag;
    // A clear cover would hide nothing.
    cover.backgroundColor = window.backgroundColor ?: [UIColor blackColor];
    cover.autoresizingMask = UIViewAutoresizingFlexibleWidth | UIViewAutoresizingFlexibleHeight;
    [window addSubview:cover];
}

static void nxUncoverWindow(UIWindow *window) {
    [[window viewWithTag:nxCoverTag] removeFromSuperview];
}

// Wails lays the WebView out over the full window; notch and home-indicator avoidance is handled by CSS safe-area rules.
// Its layout is also where the fold report and the screen cover find the WebView.
static void nxExtendWebViewLayout(void) {
    Class cls = NSClassFromString(@"WailsViewController");
    SEL sel = @selector(viewDidLayoutSubviews);
    Method method = cls ? class_getInstanceMethod(cls, sel) : NULL;
    if (!method) return;
    IMP original = method_getImplementation(method);
    method_setImplementation(method, imp_implementationWithBlock(^(UIViewController *vc) {
        ((void (*)(id, SEL))original)(vc, sel);
        UIView *webView = [vc valueForKey:@"webView"];
        nxReportFold(vc, webView);
        nxInstallScreenCover(webView);
    }));
}

// CI starts the simulator app and reads these events (.github/scripts/ios-simulator-check.mjs). A device build has none.
static void nxCheckpoint(const char *event) {
#if TARGET_OS_SIMULATOR
    NSString *path = [NSTemporaryDirectory() stringByAppendingPathComponent:@"nexterm-checkpoints.log"];
    FILE *file = fopen(path.fileSystemRepresentation, "a");
    if (!file) return;
    fprintf(file, "%d %s\n", getpid(), event);
    fclose(file);
#endif
}

extern void nextermOpenURL(const char* url);

// Go bounds and checks the links (cmd/nexterm-desktop/deep_link.go).
static void nxOpenURLs(NSSet<UIOpenURLContext *> *contexts) {
    for (UIOpenURLContext *context in contexts) {
        const char *url = context.URL.absoluteString.UTF8String;
        if (!url) continue;
        nextermOpenURL(url);
        nxCheckpoint("link");
    }
}

// Defined in the Go archive (Wails pkg/application/application_ios_delegate.m). It creates the window, starts Go and
// sends the lifecycle events.
@interface WailsSceneDelegate : UIResponder <UIWindowSceneDelegate>
@property (strong, nonatomic) UIWindow *window;
@end

// Extended in place, not subclassed: the Wails app delegate names this class for every new scene, and iOS keeps the
// class name with a scene session across app updates, so an updated app would go on without a subclass.
// nxExtendSceneDelegate exchanges each nx_ method with the one it is named after, so its call to itself runs the
// Wails method.
@interface WailsSceneDelegate (NexTerm)
@end

@implementation WailsSceneDelegate (NexTerm)

- (void)nx_scene:(UIScene *)scene willConnectToSession:(UISceneSession *)session options:(UISceneConnectionOptions *)connectionOptions {
    [self nx_scene:scene willConnectToSession:session options:connectionOptions];
    self.window.overrideUserInterfaceStyle = UIUserInterfaceStyleDark;
    nxCheckpoint(self.window ? "connected" : "connected-without-window");
    // The links that started the app; later ones arrive in openURLContexts.
    nxOpenURLs(connectionOptions.URLContexts);
}

- (void)scene:(UIScene *)scene openURLContexts:(NSSet<UIOpenURLContext *> *)URLContexts {
    nxOpenURLs(URLContexts);
}

- (void)nx_sceneDidBecomeActive:(UIScene *)scene {
    nxUncoverWindow(self.window);
    [self nx_sceneDidBecomeActive:scene];
    nxCheckpoint("active");
}

- (void)nx_sceneWillResignActive:(UIScene *)scene {
    nxCoverWindow(self.window);
    [self nx_sceneWillResignActive:scene];
    nxCheckpoint("inactive");
}

@end

static void nxExtendSceneDelegate(void) {
    Class cls = [WailsSceneDelegate class];
    SEL pairs[][2] = {
        {@selector(scene:willConnectToSession:options:), @selector(nx_scene:willConnectToSession:options:)},
        {@selector(sceneDidBecomeActive:), @selector(nx_sceneDidBecomeActive:)},
        {@selector(sceneWillResignActive:), @selector(nx_sceneWillResignActive:)},
    };
    for (size_t i = 0; i < sizeof(pairs) / sizeof(pairs[0]); i++) {
        Method original = class_getInstanceMethod(cls, pairs[i][0]);
        Method extended = class_getInstanceMethod(cls, pairs[i][1]);
        // Without the exchange a secret would stay in the app switcher and links would be lost; a Wails update that
        // renames a method must not pass unnoticed.
        NSCAssert(original && extended, @"WailsSceneDelegate has no %@", NSStringFromSelector(pairs[i][0]));
        method_exchangeImplementations(original, extended);
    }
}

int main(int argc, char * argv[]) {
    @autoreleasepool {
        // Disable buffering so stdout/stderr from Go log.Printf flush immediately
        setvbuf(stdout, NULL, _IONBF, 0);
        setvbuf(stderr, NULL, _IONBF, 0);

        nxExtendWebViewLayout();
        nxExtendSceneDelegate();

        // Call UIApplicationMain IMMEDIATELY and start NOTHING else here. Do not
        // start the Go runtime yet: starting it concurrently with UIApplicationMain
        // intermittently corrupts the FrontBoard launch handshake on a physical
        // device, so the app delegate's didFinishLaunchingWithOptions never fires
        // (blank cold launch / 0x8BADF00D). Instead, the WailsAppDelegate (provided
        // by the Go archive) starts the Go runtime itself when the scene connects,
        // i.e. only AFTER UIKit has delivered the launch, so the runtime never
        // races the launch handshake.
        return UIApplicationMain(argc, argv, nil, @"WailsAppDelegate");
    }
}
