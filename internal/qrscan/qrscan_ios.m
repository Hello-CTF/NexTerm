// The camera scanner for QR codes on iPhone and iPad; called from qrscan_ios.go via cgo. AVFoundation reads the code on
// the device. The text goes to the Go caller only and must not be logged.
#import <AVFoundation/AVFoundation.h>
#import <Foundation/Foundation.h>
#import <UIKit/UIKit.h>

#include "qrscan_ios.h"

extern void nextermQRScanFinished(long long scan_id, int code, char *text);

// The order of nativeKinds in qrscan.go.
typedef NS_ENUM(int, NXQRCode) {
    NXQRScanned,
    NXQRCancelled,
    NXQRBlocked,
    NXQRRestricted,
    NXQRNoCamera,
    NXQRFailed,
};

static void nxQRReport(long long scanID, NXQRCode code, NSString *text) {
    nextermQRScanFinished(scanID, code, (char *)text.UTF8String);
}

@interface NXQRScanController : UIViewController <AVCaptureMetadataOutputObjectsDelegate>
@property (nonatomic, assign) long long scanID;
@property (nonatomic, copy) NSString *hint;
@property (nonatomic, copy) NSString *cancelTitle;
@property (nonatomic, copy) NSString *unavailable;
@end

@implementation NXQRScanController {
    AVCaptureSession *_session;
    // startRunning blocks, so the session is driven here.
    dispatch_queue_t _queue;
    AVCaptureVideoPreviewLayer *_preview;
    UILabel *_message;
    BOOL _finished;
}

- (void)viewDidLoad {
    [super viewDidLoad];
    self.view.backgroundColor = UIColor.blackColor;
    self.view.accessibilityViewIsModal = YES;
    _queue = dispatch_queue_create("work.nexterm.qrscan", DISPATCH_QUEUE_SERIAL);
    [self addControls];

    AVCaptureDevice *camera = [AVCaptureDevice defaultDeviceWithMediaType:AVMediaTypeVideo];
    AVCaptureDeviceInput *input = camera ? [AVCaptureDeviceInput deviceInputWithDevice:camera error:nil] : nil;
    AVCaptureMetadataOutput *output = [[AVCaptureMetadataOutput alloc] init];
    AVCaptureSession *session = [[AVCaptureSession alloc] init];
    if (!input || ![session canAddInput:input] || ![session canAddOutput:output]) return;
    [session addInput:input];
    [session addOutput:output];
    if (![output.availableMetadataObjectTypes containsObject:AVMetadataObjectTypeQRCode]) return;
    [output setMetadataObjectsDelegate:self queue:dispatch_get_main_queue()];
    output.metadataObjectTypes = @[ AVMetadataObjectTypeQRCode ];
    if (@available(iOS 16.0, *)) {
        // Without this an iPad stops the camera beside another app.
        if (session.isMultitaskingCameraAccessSupported) session.multitaskingCameraAccessEnabled = YES;
    }
    _session = session;
    _preview = [AVCaptureVideoPreviewLayer layerWithSession:session];
    _preview.videoGravity = AVLayerVideoGravityResizeAspectFill;
    [self.view.layer insertSublayer:_preview atIndex:0];

    NSNotificationCenter *center = NSNotificationCenter.defaultCenter;
    [center addObserver:self selector:@selector(interrupted:) name:AVCaptureSessionWasInterruptedNotification object:session];
    [center addObserver:self selector:@selector(resumed:) name:AVCaptureSessionInterruptionEndedNotification object:session];
    [center addObserver:self selector:@selector(sessionFailed:) name:AVCaptureSessionRuntimeErrorNotification object:session];
    [center addObserver:self selector:@selector(leaving:) name:UIApplicationWillResignActiveNotification object:nil];
    [center addObserver:self selector:@selector(returned:) name:UIApplicationDidBecomeActiveNotification object:nil];
    [center addObserver:self selector:@selector(turned:) name:UIDeviceOrientationDidChangeNotification object:nil];
}

- (void)addControls {
    _message = [[UILabel alloc] init];
    _message.text = self.hint;
    _message.textColor = UIColor.whiteColor;
    _message.textAlignment = NSTextAlignmentCenter;
    _message.numberOfLines = 0;
    _message.font = [UIFont preferredFontForTextStyle:UIFontTextStyleBody];
    _message.adjustsFontForContentSizeCategory = YES;

    UIButton *cancel = [UIButton buttonWithType:UIButtonTypeSystem];
    [cancel setTitle:self.cancelTitle forState:UIControlStateNormal];
    [cancel setTitleColor:UIColor.whiteColor forState:UIControlStateNormal];
    cancel.titleLabel.font = [UIFont preferredFontForTextStyle:UIFontTextStyleHeadline];
    cancel.titleLabel.adjustsFontForContentSizeCategory = YES;
    cancel.backgroundColor = [UIColor colorWithWhite:1 alpha:0.2];
    cancel.layer.cornerRadius = 12;
    [cancel addTarget:self action:@selector(cancelTapped) forControlEvents:UIControlEventTouchUpInside];

    UIView *bar = [[UIView alloc] init];
    bar.backgroundColor = [UIColor colorWithWhite:0 alpha:0.7];
    for (UIView *view in @[ bar, _message, cancel ]) view.translatesAutoresizingMaskIntoConstraints = NO;
    [self.view addSubview:bar];
    [bar addSubview:_message];
    [bar addSubview:cancel];
    UILayoutGuide *safe = self.view.safeAreaLayoutGuide;
    [NSLayoutConstraint activateConstraints:@[
        [bar.leadingAnchor constraintEqualToAnchor:self.view.leadingAnchor],
        [bar.trailingAnchor constraintEqualToAnchor:self.view.trailingAnchor],
        [bar.bottomAnchor constraintEqualToAnchor:self.view.bottomAnchor],
        [_message.topAnchor constraintEqualToAnchor:bar.topAnchor constant:16],
        [_message.leadingAnchor constraintEqualToAnchor:safe.leadingAnchor constant:16],
        [_message.trailingAnchor constraintEqualToAnchor:safe.trailingAnchor constant:-16],
        [cancel.topAnchor constraintEqualToAnchor:_message.bottomAnchor constant:12],
        [cancel.centerXAnchor constraintEqualToAnchor:safe.centerXAnchor],
        [cancel.widthAnchor constraintGreaterThanOrEqualToConstant:160],
        [cancel.heightAnchor constraintGreaterThanOrEqualToConstant:48],
        [cancel.bottomAnchor constraintEqualToAnchor:safe.bottomAnchor constant:-16],
    ]];
}

- (void)viewDidAppear:(BOOL)animated {
    [super viewDidAppear:animated];
    if (_finished) {
        // Closed while it was still appearing, when UIKit ignores a dismissal.
        [self.presentingViewController dismissViewControllerAnimated:NO completion:nil];
        return;
    }
    if (!_session) {
        [self finish:NXQRFailed text:nil];
        return;
    }
    [self startSession];
}

- (void)startSession {
    if (_finished) return;
    AVCaptureSession *session = _session;
    dispatch_async(_queue, ^{
        [session startRunning];
    });
}

- (void)viewDidLayoutSubviews {
    [super viewDidLayoutSubviews];
    [CATransaction begin];
    [CATransaction setDisableActions:YES];
    _preview.frame = self.view.bounds;
    [CATransaction commit];
    UIInterfaceOrientation orientation = self.view.window.windowScene.interfaceOrientation;
    if (orientation == UIInterfaceOrientationUnknown) return;
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
    // The replacement needs iOS 17. Both enums have the same values.
    AVCaptureConnection *connection = _preview.connection;
    if (connection.isVideoOrientationSupported) connection.videoOrientation = (AVCaptureVideoOrientation)orientation;
#pragma clang diagnostic pop
}

- (void)turned:(NSNotification *)note {
    // Turning an iPad upside down changes no size, so nothing else asks for a layout. The interface follows the device
    // a moment later. A code is read whichever way up; only the picture depends on this.
    __weak NXQRScanController *weakSelf = self;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, NSEC_PER_SEC / 2), dispatch_get_main_queue(), ^{
        [weakSelf.view setNeedsLayout];
    });
}

// The session notifications arrive on any thread.
- (void)showMessage:(NSString *)text {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (self->_finished || [self->_message.text isEqualToString:text]) return;
        self->_message.text = text;
        UIAccessibilityPostNotification(UIAccessibilityAnnouncementNotification, text);
    });
}

- (void)interrupted:(NSNotification *)note {
    NSInteger reason = [note.userInfo[AVCaptureSessionInterruptionReasonKey] integerValue];
    if (reason == AVCaptureSessionInterruptionReasonVideoDeviceNotAvailableInBackground) return;
    [self showMessage:self.unavailable];
}

// The system resumes the session itself.
- (void)resumed:(NSNotification *)note {
    [self showMessage:self.hint];
}

- (void)sessionFailed:(NSNotification *)note {
    NSError *error = note.userInfo[AVCaptureSessionErrorKey];
    dispatch_async(dispatch_get_main_queue(), ^{
        if (error.code == AVErrorMediaServicesWereReset) [self startSession];
        else [self finish:NXQRFailed text:nil];
    });
}

// The picture of the app switcher must not show the secret code.
- (void)leaving:(NSNotification *)note {
    _preview.hidden = YES;
}

- (void)returned:(NSNotification *)note {
    _preview.hidden = NO;
}

- (void)captureOutput:(AVCaptureOutput *)output didOutputMetadataObjects:(NSArray<__kindof AVMetadataObject *> *)objects fromConnection:(AVCaptureConnection *)connection {
    for (AVMetadataObject *object in objects) {
        if (![object isKindOfClass:[AVMetadataMachineReadableCodeObject class]]) continue;
        NSString *text = ((AVMetadataMachineReadableCodeObject *)object).stringValue;
        if (text.length == 0) continue;
        [self finish:NXQRScanned text:text];
        return;
    }
}

- (void)cancelTapped {
    [self finish:NXQRCancelled text:nil];
}

// The VoiceOver gesture for "back".
- (BOOL)accessibilityPerformEscape {
    [self finish:NXQRCancelled text:nil];
    return YES;
}

- (void)viewDidDisappear:(BOOL)animated {
    [super viewDidDisappear:animated];
    [self finish:NXQRCancelled text:nil];
}

// Every way out of the scanner: releases the camera, closes the view and answers, once.
- (void)finish:(NXQRCode)code text:(NSString *)text {
    if (_finished) return;
    _finished = YES;
    [NSNotificationCenter.defaultCenter removeObserver:self];
    AVCaptureSession *session = _session;
    if (session) {
        dispatch_async(_queue, ^{
            [session stopRunning];
        });
    }
    long long scanID = self.scanID;
    if (!self.presentingViewController) {
        nxQRReport(scanID, code, text);
        return;
    }
    [self.presentingViewController dismissViewControllerAnimated:YES completion:^{
        nxQRReport(scanID, code, text);
    }];
}

@end

// Main thread. The scan being opened or shown, or 0, and its view once it exists.
static long long nxQRActive;
static __weak NXQRScanController *nxQRController;

static UIViewController *nxQRPresenter(void) {
    for (UIScene *scene in UIApplication.sharedApplication.connectedScenes) {
        if (![scene isKindOfClass:[UIWindowScene class]]) continue;
        for (UIWindow *window in ((UIWindowScene *)scene).windows) {
            if (!window.isKeyWindow) continue;
            UIViewController *top = window.rootViewController;
            while (top.presentedViewController && !top.presentedViewController.isBeingDismissed) top = top.presentedViewController;
            return top;
        }
    }
    return nil;
}

static void nxQRPresent(long long scanID, NSString *hint, NSString *cancel, NSString *unavailable) {
    UIViewController *presenter = nxQRPresenter();
    if (!presenter) {
        nxQRReport(scanID, NXQRFailed, nil);
        return;
    }
    NXQRScanController *controller = [[NXQRScanController alloc] init];
    controller.scanID = scanID;
    controller.hint = hint;
    controller.cancelTitle = cancel;
    controller.unavailable = unavailable;
    controller.modalPresentationStyle = UIModalPresentationFullScreen;
    nxQRController = controller;
    [presenter presentViewController:controller animated:YES completion:nil];
}

static NSString *nxQRString(const char *text) {
    return (text ? [NSString stringWithUTF8String:text] : nil) ?: @"";
}

void nx_qr_scan_open(long long scanID, const char *chint, const char *ccancel, const char *cunavailable) {
    NSString *hint = nxQRString(chint);
    NSString *cancel = nxQRString(ccancel);
    NSString *unavailable = nxQRString(cunavailable);
    dispatch_async(dispatch_get_main_queue(), ^{
        nxQRActive = scanID;
        if (![AVCaptureDevice defaultDeviceWithMediaType:AVMediaTypeVideo]) {
            nxQRReport(scanID, NXQRNoCamera, nil);
            return;
        }
        switch ([AVCaptureDevice authorizationStatusForMediaType:AVMediaTypeVideo]) {
            case AVAuthorizationStatusAuthorized:
                nxQRPresent(scanID, hint, cancel, unavailable);
                return;
            case AVAuthorizationStatusRestricted:
                nxQRReport(scanID, NXQRRestricted, nil);
                return;
            case AVAuthorizationStatusNotDetermined: {
                [AVCaptureDevice requestAccessForMediaType:AVMediaTypeVideo completionHandler:^(BOOL granted) {
                    dispatch_async(dispatch_get_main_queue(), ^{
                        // Closed while the system asked.
                        if (nxQRActive != scanID) return;
                        // iOS asks only once, so a refusal can be undone in its settings only.
                        if (granted) nxQRPresent(scanID, hint, cancel, unavailable);
                        else nxQRReport(scanID, NXQRBlocked, nil);
                    });
                }];
                return;
            }
            default:
                nxQRReport(scanID, NXQRBlocked, nil);
        }
    });
}

void nx_qr_scan_close(long long scanID) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (nxQRActive != scanID) return;
        nxQRActive = 0;
        [nxQRController finish:NXQRCancelled text:nil];
    });
}

bool nx_qr_open_settings(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        NSURL *url = [NSURL URLWithString:UIApplicationOpenSettingsURLString];
        [UIApplication.sharedApplication openURL:url options:@{} completionHandler:nil];
    });
    return true;
}
