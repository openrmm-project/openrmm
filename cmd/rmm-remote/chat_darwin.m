//go:build darwin && cgo

#import <Cocoa/Cocoa.h>
#import <ApplicationServices/ApplicationServices.h>
#import <CoreGraphics/CoreGraphics.h>
extern void rmmChatSend(char *text);
extern void rmmApprovalDecided(int decision);
// How the window names the person here and the technician.
static NSString *selfLabel;
static NSString *techLabel;
static NSImage *customBrandLogo;

@interface RMMChatController : NSObject <NSWindowDelegate>
@property(strong) NSWindow *window;
@property(strong) NSTextView *history;
@property(strong) NSTextField *input;
@property(strong) NSTextField *emptyHint;
@property(assign) int lastRole;
@property(copy) NSString *lastSender;
@property(copy) NSString *lastMinute;
- (instancetype)initWithTitle:(NSString *)title logo:(NSImage *)logo;
- (void)send:(id)sender;
- (void)append:(NSString *)text role:(int)role;
@end

// The layout matches the Windows and Linux chat (chat_windows.go): a header
// with the logo, the messages, and a composer band with the input and Send.
// Like theirs, the window is always light: a company logo made for a white
// background would vanish on a dark one. Its texts are those of chat.go.
static const CGFloat kChatW = 380, kChatH = 520, kChatHeaderH = 48, kChatComposerH = 60, kChatPad = 16;

// rmmChatRoleColor is the sender-label color for a chat role: green for the
// person here (0), purple for the technician (1), orange for a guest (2).
// Each has a dark shade for light mode and a light shade for dark mode.
static NSColor *rmmChatRoleColor(int role) {
    static NSColor *colors[3];
    int i = (role == 1 || role == 2) ? role : 0;
    if (!colors[i]) {
        static const CGFloat light[3][3] = {{0.08, 0.42, 0.22}, {0.44, 0.21, 0.66}, {0.63, 0.36, 0.00}};
        static const CGFloat dark[3][3]  = {{0.64, 0.91, 0.71}, {0.85, 0.71, 1.00}, {0.96, 0.76, 0.42}};
        colors[i] = [[NSColor colorWithName:nil dynamicProvider:^NSColor *(NSAppearance *appearance) {
            NSAppearanceName match = [appearance bestMatchFromAppearancesWithNames:@[NSAppearanceNameAqua, NSAppearanceNameDarkAqua]];
            const CGFloat *c = [match isEqualToString:NSAppearanceNameDarkAqua] ? dark[i] : light[i];
            return [NSColor colorWithSRGBRed:c[0] green:c[1] blue:c[2] alpha:1];
        }] retain];
    }
    return colors[i];
}

static NSBox *rmmChatSeparator(NSRect frame, NSAutoresizingMaskOptions mask) {
    NSBox *line = [[[NSBox alloc] initWithFrame:frame] autorelease];
    line.boxType = NSBoxSeparator;
    line.autoresizingMask = mask;
    return line;
}

@implementation RMMChatController
- (instancetype)initWithTitle:(NSString *)title logo:(NSImage *)logo {
    self = [super init];
    if (!self) return nil;
    NSString *winTitle = (title && title.length) ? title : @"OpenRMM — Chat with technician";
    self.window = [[[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, kChatW, kChatH)
        styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable | NSWindowStyleMaskMiniaturizable | NSWindowStyleMaskResizable
        backing:NSBackingStoreBuffered defer:NO] autorelease];
    // The title stays set for Mission Control and VoiceOver, but is not drawn:
    // the logo below names the window. The title bar takes the window's color,
    // so it reads as part of the header.
    self.window.title = winTitle;
    self.window.titleVisibility = NSWindowTitleHidden;
    self.window.titlebarAppearsTransparent = YES;
    self.window.appearance = [NSAppearance appearanceNamed:NSAppearanceNameAqua];
    self.window.backgroundColor = [NSColor textBackgroundColor];
    self.window.contentMinSize = NSMakeSize(320, 360);
    // Above other windows, as on Windows: the app has no Dock icon to bring
    // the chat back once another window covers it.
    self.window.level = NSFloatingWindowLevel;
    self.window.delegate = self;
    self.window.releasedWhenClosed = NO;
    NSView *content = self.window.contentView;

    // Header: the company logo alone (wide logos keep their aspect ratio), or
    // the OpenRMM icon and name when no logo is set.
    CGFloat headerY = kChatH - kChatHeaderH;
    if (logo) {
        NSImageView *logoView = [[[NSImageView alloc] initWithFrame:NSMakeRect(kChatPad, headerY + (kChatHeaderH - 32) / 2, 200, 32)] autorelease];
        logoView.image = logo;
        logoView.imageScaling = NSImageScaleProportionallyUpOrDown;
        logoView.imageAlignment = NSImageAlignLeft;
        logoView.autoresizingMask = NSViewMinYMargin;
        [content addSubview:logoView];
    } else {
        CGFloat markX = kChatPad;
        NSImage *mark = [NSApp applicationIconImage];
        if (mark) {
            NSImageView *markView = [[[NSImageView alloc] initWithFrame:NSMakeRect(kChatPad, headerY + (kChatHeaderH - 32) / 2, 32, 32)] autorelease];
            markView.image = mark;
            markView.imageScaling = NSImageScaleProportionallyUpOrDown;
            markView.autoresizingMask = NSViewMinYMargin;
            [content addSubview:markView];
            markX += 32 + 8;
        }
        NSTextField *name = [NSTextField labelWithString:@"OpenRMM"];
        name.font = [NSFont systemFontOfSize:15 weight:NSFontWeightSemibold];
        name.textColor = [NSColor labelColor];
        [name sizeToFit];
        [name setFrameOrigin:NSMakePoint(markX, headerY + (kChatHeaderH - name.frame.size.height) / 2)];
        name.autoresizingMask = NSViewMinYMargin;
        [content addSubview:name];
    }
    // What the window is, for someone who did not open it.
    NSTextField *tag = [NSTextField labelWithString:@"Remote support"];
    tag.font = [NSFont systemFontOfSize:11];
    tag.textColor = [NSColor secondaryLabelColor];
    [tag sizeToFit];
    [tag setFrameOrigin:NSMakePoint(kChatW - kChatPad - tag.frame.size.width, headerY + (kChatHeaderH - tag.frame.size.height) / 2)];
    tag.autoresizingMask = NSViewMinXMargin | NSViewMinYMargin;
    [content addSubview:tag];
    [content addSubview:rmmChatSeparator(NSMakeRect(0, headerY, kChatW, 1), NSViewWidthSizable | NSViewMinYMargin)];

    // Messages, between the header and the composer.
    NSScrollView *scroll = [[[NSScrollView alloc] initWithFrame:NSMakeRect(0, kChatComposerH, kChatW, headerY - kChatComposerH)] autorelease];
    scroll.autoresizingMask = NSViewWidthSizable | NSViewHeightSizable;
    scroll.borderType = NSNoBorder;
    scroll.drawsBackground = NO;
    scroll.hasVerticalScroller = YES;
    scroll.autohidesScrollers = YES;
    self.history = [[[NSTextView alloc] initWithFrame:scroll.contentView.bounds] autorelease];
    self.history.editable = NO;
    self.history.selectable = YES;
    self.history.richText = YES;
    self.history.verticallyResizable = YES;
    self.history.autoresizingMask = NSViewWidthSizable;
    self.history.textContainer.widthTracksTextView = YES;
    self.history.textContainerInset = NSMakeSize(kChatPad - self.history.textContainer.lineFragmentPadding, 12);
    self.history.backgroundColor = [NSColor textBackgroundColor];
    scroll.documentView = self.history;
    [content addSubview:scroll];

    // Until the first message, a hint says what the window is for.
    NSMutableParagraphStyle *centered = [[[NSMutableParagraphStyle alloc] init] autorelease];
    centered.alignment = NSTextAlignmentCenter;
    centered.paragraphSpacing = 4;
    NSMutableAttributedString *hint = [[[NSMutableAttributedString alloc] initWithString:@"Your technician is connected\n" attributes:@{
        NSFontAttributeName:[NSFont systemFontOfSize:13 weight:NSFontWeightSemibold],
        NSForegroundColorAttributeName:[NSColor labelColor], NSParagraphStyleAttributeName:centered}] autorelease];
    [hint appendAttributedString:[[[NSAttributedString alloc] initWithString:@"Messages from your technician will appear here.\nType below to reply." attributes:@{
        NSFontAttributeName:[NSFont systemFontOfSize:12],
        NSForegroundColorAttributeName:[NSColor secondaryLabelColor], NSParagraphStyleAttributeName:centered}] autorelease]];
    CGFloat midY = kChatComposerH + (headerY - kChatComposerH) / 2;
    self.emptyHint = [NSTextField wrappingLabelWithString:@""];
    self.emptyHint.attributedStringValue = hint;
    self.emptyHint.frame = NSMakeRect(kChatPad * 2, midY - 30, kChatW - kChatPad * 4, 60);
    self.emptyHint.autoresizingMask = NSViewWidthSizable | NSViewMinYMargin | NSViewMaxYMargin;
    [content addSubview:self.emptyHint];

    // Composer: a band in the window's control color with the input and Send.
    NSBox *composer = [[[NSBox alloc] initWithFrame:NSMakeRect(0, 0, kChatW, kChatComposerH)] autorelease];
    composer.boxType = NSBoxCustom;
    composer.titlePosition = NSNoTitle;
    composer.borderWidth = 0;
    composer.borderColor = [NSColor clearColor];
    composer.fillColor = [NSColor windowBackgroundColor];
    composer.contentViewMargins = NSZeroSize;
    composer.autoresizingMask = NSViewWidthSizable | NSViewMaxYMargin;
    [content addSubview:composer];
    [content addSubview:rmmChatSeparator(NSMakeRect(0, kChatComposerH - 1, kChatW, 1), NSViewWidthSizable | NSViewMaxYMargin)];

    // The input and Send share one center line: their alignment rects (what
    // they draw, without the button's shadow margins) are the same height.
    CGFloat sendW = 76, controlH = 24, controlY = (kChatComposerH - controlH) / 2;
    self.input = [[[NSTextField alloc] initWithFrame:NSMakeRect(kChatPad, controlY, kChatW - 2 * kChatPad - sendW - 8, controlH)] autorelease];
    self.input.bezelStyle = NSTextFieldRoundedBezel;
    self.input.font = [NSFont systemFontOfSize:13];
    self.input.autoresizingMask = NSViewWidthSizable | NSViewMaxYMargin;
    self.input.placeholderString = @"Type a message…";
    self.input.target = self;
    self.input.action = @selector(send:);
    [content addSubview:self.input];
    NSButton *button = [[[NSButton alloc] initWithFrame:NSMakeRect(0, 0, sendW, 32)] autorelease];
    button.title = @"Send";
    button.bezelStyle = NSBezelStyleRounded;
    button.frame = [button frameForAlignmentRect:NSMakeRect(kChatW - kChatPad - sendW, controlY, sendW, controlH)];
    button.keyEquivalent = @"\r"; // the default button: drawn in the accent color
    button.autoresizingMask = NSViewMinXMargin | NSViewMaxYMargin;
    button.target = self;
    button.action = @selector(send:);
    [content addSubview:button];

    // Bottom right, where a chat is expected; it does not steal focus from
    // the remote desktop.
    NSScreen *screen = [NSScreen mainScreen];
    if (screen) {
        NSRect vf = screen.visibleFrame;
        NSRect f = self.window.frame;
        [self.window setFrameOrigin:NSMakePoint(NSMaxX(vf) - f.size.width - 16, vf.origin.y + 16)];
    } else {
        [self.window center];
    }
    [self.window orderFront:nil];
    return self;
}
- (void)dealloc {
    self.window.delegate = nil;
    [_window release];
    [_history release];
    [_input release];
    [_emptyHint release];
    [_lastSender release];
    [_lastMinute release];
    [super dealloc];
}
- (BOOL)windowShouldClose:(NSWindow *)sender { [sender orderOut:nil]; return NO; }
- (void)send:(id)sender {
    NSString *text = [self.input.stringValue stringByTrimmingCharactersInSet:NSCharacterSet.whitespaceAndNewlineCharacterSet];
    if (!text.length) return;
    rmmChatSend((char *)text.UTF8String); // Go copies before returning
    [self append:text role:0];
    self.input.stringValue = @"";
}
// role: 0 the person here (selfLabel), 1 the technician (techLabel), 2 a guest,
// whose text reads "<name> (guest): <text>" (chatLine in chat.go). Each message
// shows the sender and the time, then the text; a burst from the same sender in
// the same minute reads as one message.
- (void)append:(NSString *)text role:(int)role {
    NSString *sender = role == 1 ? (techLabel ? techLabel : @"Technician") : (selfLabel ? selfLabel : @"You");
    NSString *body = text;
    if (role == 2) {
        NSRange colon = [text rangeOfString:@" (guest): "];
        if (colon.location != NSNotFound && colon.location > 0) {
            sender = [text substringToIndex:NSMaxRange(colon) - 2];
            body = [text substringFromIndex:NSMaxRange(colon)];
        } else {
            sender = @"Guest";
        }
    }
    NSString *minute = [NSDateFormatter localizedStringFromDate:[NSDate date]
        dateStyle:NSDateFormatterNoStyle timeStyle:NSDateFormatterShortStyle];
    BOOL first = self.history.textStorage.length == 0;
    BOOL group = !first && role == self.lastRole && [sender isEqualToString:self.lastSender] && [minute isEqualToString:self.lastMinute];

    NSMutableAttributedString *entry = [[[NSMutableAttributedString alloc] init] autorelease];
    NSMutableParagraphStyle *bodyStyle = [[[NSMutableParagraphStyle alloc] init] autorelease];
    bodyStyle.paragraphSpacingBefore = group ? 4 : 2;
    if (!group) {
        NSMutableParagraphStyle *nameStyle = [[[NSMutableParagraphStyle alloc] init] autorelease];
        nameStyle.paragraphSpacingBefore = first ? 0 : 14;
        [entry appendAttributedString:[[[NSAttributedString alloc] initWithString:(first ? sender : [@"\n" stringByAppendingString:sender]) attributes:@{
            NSForegroundColorAttributeName:rmmChatRoleColor(role),
            NSFontAttributeName:[NSFont systemFontOfSize:13 weight:NSFontWeightSemibold],
            NSParagraphStyleAttributeName:nameStyle}] autorelease]];
        [entry appendAttributedString:[[[NSAttributedString alloc] initWithString:[@"  " stringByAppendingString:minute] attributes:@{
            NSForegroundColorAttributeName:[NSColor secondaryLabelColor],
            NSFontAttributeName:[NSFont systemFontOfSize:11],
            NSParagraphStyleAttributeName:nameStyle}] autorelease]];
    }
    [entry appendAttributedString:[[[NSAttributedString alloc] initWithString:[@"\n" stringByAppendingString:body] attributes:@{
        NSForegroundColorAttributeName:[NSColor labelColor],
        NSFontAttributeName:[NSFont systemFontOfSize:13],
        NSParagraphStyleAttributeName:bodyStyle}] autorelease]];
    [self.history.textStorage appendAttributedString:entry];
    self.lastRole = role;
    self.lastSender = sender;
    self.lastMinute = minute;
    self.emptyHint.hidden = YES;
    [self.history scrollRangeToVisible:NSMakeRange(self.history.string.length, 0)];
    [self.window orderFront:nil];
}
@end

@interface RMMApprovalController : NSObject <NSWindowDelegate>
@property(strong) NSWindow *window;
@property(strong) NSTextField *countdownLabel;
@property(strong) NSTimer *timer;
@property(strong) NSDate *deadline;
@property(assign) BOOL finished;
- (instancetype)initWithTitle:(NSString *)title message:(NSString *)message logo:(NSImage *)logo timeoutSec:(int)timeoutSec;
- (void)finishWithCode:(int)code;
@end

static RMMApprovalController *approvalController;

@implementation RMMApprovalController
- (instancetype)initWithTitle:(NSString *)title message:(NSString *)message logo:(NSImage *)logo timeoutSec:(int)timeoutSec {
    self = [super init];
    if (!self) return nil;
    NSInteger sec = timeoutSec > 0 ? timeoutSec : 600;
    self.deadline = [NSDate dateWithTimeIntervalSinceNow:(NSTimeInterval)sec];
    // The same look as the chat (RMMChatController): a light window, the
    // header with the logo and what the window is at the right, the request,
    // and a footer band with the buttons.
    const CGFloat W = 420, H = 200, footerH = 56, headerY = H - kChatHeaderH;
    self.window = [[[NSWindow alloc] initWithContentRect:NSMakeRect(0, 0, W, H)
        styleMask:NSWindowStyleMaskTitled | NSWindowStyleMaskClosable
        backing:NSBackingStoreBuffered defer:NO] autorelease];
    // The title stays set for Mission Control and VoiceOver, but is not drawn.
    self.window.title = (title && title.length) ? title : @"Remote access request";
    self.window.titleVisibility = NSWindowTitleHidden;
    self.window.titlebarAppearsTransparent = YES;
    self.window.appearance = [NSAppearance appearanceNamed:NSAppearanceNameAqua];
    self.window.backgroundColor = [NSColor textBackgroundColor];
    self.window.level = NSFloatingWindowLevel;
    self.window.delegate = self;
    self.window.releasedWhenClosed = NO;
    NSView *content = self.window.contentView;

    if (logo) {
        NSImageView *logoView = [[[NSImageView alloc] initWithFrame:NSMakeRect(kChatPad, headerY + (kChatHeaderH - 32) / 2, 200, 32)] autorelease];
        logoView.image = logo;
        logoView.imageScaling = NSImageScaleProportionallyUpOrDown;
        logoView.imageAlignment = NSImageAlignLeft;
        [content addSubview:logoView];
    } else {
        CGFloat markX = kChatPad;
        NSImage *mark = [NSApp applicationIconImage];
        if (mark) {
            NSImageView *markView = [[[NSImageView alloc] initWithFrame:NSMakeRect(kChatPad, headerY + (kChatHeaderH - 32) / 2, 32, 32)] autorelease];
            markView.image = mark;
            markView.imageScaling = NSImageScaleProportionallyUpOrDown;
            [content addSubview:markView];
            markX += 32 + 8;
        }
        NSTextField *name = [NSTextField labelWithString:@"OpenRMM"];
        name.font = [NSFont systemFontOfSize:15 weight:NSFontWeightSemibold];
        name.textColor = [NSColor labelColor];
        [name sizeToFit];
        [name setFrameOrigin:NSMakePoint(markX, headerY + (kChatHeaderH - name.frame.size.height) / 2)];
        [content addSubview:name];
    }
    NSTextField *tag = [NSTextField labelWithString:@"Remote access request"];
    tag.font = [NSFont systemFontOfSize:11];
    tag.textColor = [NSColor secondaryLabelColor];
    [tag sizeToFit];
    [tag setFrameOrigin:NSMakePoint(W - kChatPad - tag.frame.size.width, headerY + (kChatHeaderH - tag.frame.size.height) / 2)];
    [content addSubview:tag];
    [content addSubview:rmmChatSeparator(NSMakeRect(0, headerY, W, 1), 0)];

    NSTextField *msgLabel = [NSTextField wrappingLabelWithString:message ? message : @"A technician is requesting remote desktop access to this computer."];
    msgLabel.font = [NSFont systemFontOfSize:13 weight:NSFontWeightSemibold];
    msgLabel.textColor = [NSColor labelColor];
    msgLabel.frame = NSMakeRect(kChatPad, headerY - 12 - 52, W - 2 * kChatPad, 52);
    [content addSubview:msgLabel];

    self.countdownLabel = [NSTextField labelWithString:@""];
    self.countdownLabel.textColor = [NSColor secondaryLabelColor];
    self.countdownLabel.font = [NSFont systemFontOfSize:12];
    self.countdownLabel.frame = NSMakeRect(kChatPad, headerY - 12 - 52 - 4 - 18, W - 2 * kChatPad, 18);
    [self updateCountdownText];
    [content addSubview:self.countdownLabel];

    NSBox *footer = [[[NSBox alloc] initWithFrame:NSMakeRect(0, 0, W, footerH)] autorelease];
    footer.boxType = NSBoxCustom;
    footer.titlePosition = NSNoTitle;
    footer.borderWidth = 0;
    footer.borderColor = [NSColor clearColor];
    footer.fillColor = [NSColor windowBackgroundColor];
    footer.contentViewMargins = NSZeroSize;
    [content addSubview:footer];
    [content addSubview:rmmChatSeparator(NSMakeRect(0, footerH - 1, W, 1), 0)];

    CGFloat btnW = 88, btnH = 24, btnY = (footerH - btnH) / 2;
    NSButton *denyBtn = [[[NSButton alloc] initWithFrame:NSMakeRect(0, 0, btnW, 32)] autorelease];
    denyBtn.title = @"Deny";
    denyBtn.bezelStyle = NSBezelStyleRounded;
    denyBtn.frame = [denyBtn frameForAlignmentRect:NSMakeRect(W - kChatPad - btnW, btnY, btnW, btnH)];
    denyBtn.keyEquivalent = @"\033"; // Escape denies
    denyBtn.target = self;
    denyBtn.action = @selector(onDeny:);
    [content addSubview:denyBtn];

    NSButton *allowBtn = [[[NSButton alloc] initWithFrame:NSMakeRect(0, 0, btnW, 32)] autorelease];
    allowBtn.title = @"Allow";
    allowBtn.bezelStyle = NSBezelStyleRounded;
    allowBtn.frame = [allowBtn frameForAlignmentRect:NSMakeRect(W - kChatPad - btnW - 8 - btnW, btnY, btnW, btnH)];
    // Tinted with the accent color, as on Windows and Linux. Deliberately no
    // Return keyEquivalent, so an accidental Enter never grants access.
    allowBtn.bezelColor = [NSColor controlAccentColor];
    allowBtn.target = self;
    allowBtn.action = @selector(onAllow:);
    [content addSubview:allowBtn];

    [self.window center];
    [NSApp activateIgnoringOtherApps:YES];
    [self.window makeKeyAndOrderFront:nil];
    [self.window makeFirstResponder:denyBtn];

    self.timer = [NSTimer scheduledTimerWithTimeInterval:1.0 target:self selector:@selector(onTick:) userInfo:nil repeats:YES];
    return self;
}
- (NSInteger)remainingSeconds {
    NSTimeInterval rem = self.deadline ? [self.deadline timeIntervalSinceNow] : 0;
    if (rem <= 0) return 0;
    return (NSInteger)ceil(rem);
}
- (void)updateCountdownText {
    NSInteger s = [self remainingSeconds];
    self.countdownLabel.stringValue = [NSString stringWithFormat:@"Auto-denies in %ld:%02ld", (long)(s / 60), (long)(s % 60)];
}
- (void)onTick:(NSTimer *)t {
    if (self.finished) return;
    if ([self remainingSeconds] <= 0) {
        [self finishWithCode:3]; // timeout
        return;
    }
    [self updateCountdownText];
}
- (void)onAllow:(id)sender { [self finishWithCode:1]; }
- (void)onDeny:(id)sender { [self finishWithCode:2]; }
- (BOOL)windowShouldClose:(NSWindow *)sender { [self finishWithCode:2]; return NO; }
- (void)finishWithCode:(int)code {
    if (self.finished) return;
    self.finished = YES;
    [self.timer invalidate];
    self.timer = nil;
    [self.window orderOut:nil];
    rmmApprovalDecided(code);
    if (approvalController == self) {
        RMMApprovalController *old = approvalController;
        approvalController = nil;
        // Release after current AppKit event unwinds so sender/window stay valid.
        dispatch_async(dispatch_get_main_queue(), ^{
            [old release];
        });
    }
}
- (void)dealloc {
    [self.timer invalidate];
    self.window.delegate = nil;
    [_timer release];
    [_deadline release];
    [_countdownLabel release];
    [_window release];
    [super dealloc];
}
@end

static RMMChatController *chat;
static NSWindow *sessionBannerWindow;
static NSAlert *permissionAlert;

// TCC request functions can be called from any thread, but a LaunchAgent's
// consent sheet is only reliable when the request originates on the AppKit main
// thread that owns the host UI.
int rmmRequestScreenCapture(void) {
    __block BOOL allowed = NO;
    void (^request)(void) = ^{
        allowed = CGPreflightScreenCaptureAccess() || CGRequestScreenCaptureAccess();
    };
    if ([NSThread isMainThread]) request();
    else dispatch_sync(dispatch_get_main_queue(), request);
    return allowed ? 1 : 0;
}

// Either grant lets CGEventPost reach the HID tap: Accessibility, which is what
// Privacy & Security ▸ Accessibility lists and what adding the app there by
// hand gives, or the narrower "post events" one.
int rmmInputTrusted(void) {
    return (AXIsProcessTrusted() || CGPreflightPostEventAccess()) ? 1 : 0;
}

// Asks through Accessibility, not CGRequestPostEventAccess. On macOS 15.8 the
// latter puts its consent sheet up, but the app never appears in the
// Accessibility list the sheet sends the person to, so there was nothing to
// switch on and the app had to be added by hand. AXIsProcessTrustedWithOptions
// with the prompt option adds the app to that list (switched off) and shows
// the same kind of sheet. Only one of the two is asked: macOS drops a second
// prompt while the first is on screen.
int rmmRequestPostEvents(void) {
    __block BOOL allowed = NO;
    void (^request)(void) = ^{
        if (rmmInputTrusted()) {
            allowed = YES;
            return;
        }
        NSDictionary *options = @{(id)kAXTrustedCheckOptionPrompt: @YES};
        allowed = AXIsProcessTrustedWithOptions((CFDictionaryRef)options);
    };
    if ([NSThread isMainThread]) request();
    else dispatch_sync(dispatch_get_main_queue(), request);
    return allowed ? 1 : 0;
}

static void rmmOpenPrivacyPane(NSString *pane) {
    NSString *value = [NSString stringWithFormat:@"x-apple.systempreferences:com.apple.preference.security?%@", pane];
    [[NSWorkspace sharedWorkspace] openURL:[NSURL URLWithString:value]];
}

// macOS normally presents its own consent sheet on the first request. It does
// not promise to present it again after a denial, so follow up with an OpenRMM
// alert that tells the person at the Mac what is missing and opens the exact
// Privacy & Security pane. Recheck first in case the native sheet was accepted.
void rmmPermissionNotice(int screenAllowed, int accessibilityAllowed) {
    if (screenAllowed && accessibilityAllowed) return;
    dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 2 * NSEC_PER_SEC), dispatch_get_main_queue(), ^{
        BOOL screenMissing = !CGPreflightScreenCaptureAccess();
        // The caller says "allowed" also while the Accessibility request is
        // still to come: macOS takes one prompt at a time, and until the sidecar
        // has asked, the app is not in the Accessibility list to be switched on.
        BOOL accessibilityMissing = !accessibilityAllowed && !rmmInputTrusted();
        if (!screenMissing && !accessibilityMissing) return;

        if (!chat || !chat.window || permissionAlert) return;
        NSAlert *alert = [[NSAlert alloc] init];
        permissionAlert = alert;
        alert.alertStyle = NSAlertStyleWarning;
        alert.messageText = @"OpenRMM Remote needs permission";
        if (screenMissing && accessibilityMissing) {
            alert.informativeText = @"Allow Screen & System Audio Recording to share the display and Accessibility to control the keyboard and mouse. Reopen the remote session after enabling them.";
        } else if (screenMissing) {
            alert.informativeText = @"Allow Screen & System Audio Recording for OpenRMM Remote, then reopen the remote session.";
        } else {
            alert.informativeText = @"Allow Accessibility for OpenRMM Remote to use the keyboard, mouse, paste shortcut and Force Quit shortcut.";
        }

        NSMutableArray *panes = [NSMutableArray array];
        if (screenMissing) {
            [alert addButtonWithTitle:@"Screen Recording…"];
            [panes addObject:@"Privacy_ScreenCapture"];
        }
        if (accessibilityMissing) {
            [alert addButtonWithTitle:@"Accessibility…"];
            [panes addObject:@"Privacy_Accessibility"];
        }
        [alert addButtonWithTitle:@"Later"];
        NSArray *paneChoices = [[panes copy] autorelease];
        [NSApp activateIgnoringOtherApps:YES];
        [chat.window makeKeyAndOrderFront:nil];
        [alert beginSheetModalForWindow:chat.window completionHandler:^(NSModalResponse response) {
            NSInteger index = response - NSAlertFirstButtonReturn;
            if (index >= 0 && index < (NSInteger)paneChoices.count) {
                rmmOpenPrivacyPane([paneChoices objectAtIndex:(NSUInteger)index]);
            }
            [permissionAlert release];
            permissionAlert = nil;
        }];
    });
}

void rmmUIRun(void) {
    @autoreleasepool {
        [NSApplication sharedApplication];
        [NSApp setActivationPolicy:NSApplicationActivationPolicyAccessory];
        [NSApp run];
    }
}
void rmmUIStop(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        [NSApp stop:nil];
        [NSApp postEvent:[NSEvent otherEventWithType:NSEventTypeApplicationDefined location:NSZeroPoint
            modifierFlags:0 timestamp:0 windowNumber:0 context:nil subtype:0 data1:0 data2:0] atStart:YES];
    });
}
void rmmChatOpen(const char *selfName, const char *techName, const char *title, const void *logoData, int logoLen) {
    NSString *label = [[NSString alloc] initWithUTF8String:selfName ? selfName : ""];
    if (!label.length) { [label release]; label = [@"You" copy]; }
    NSString *tLabel = [[NSString alloc] initWithUTF8String:techName ? techName : ""];
    if (!tLabel.length) { [tLabel release]; tLabel = [@"Technician" copy]; }
    NSString *wTitle = [[NSString alloc] initWithUTF8String:title ? title : ""];
    NSData *pngCopy = (logoData && logoLen > 0) ? [[NSData alloc] initWithBytes:logoData length:(NSUInteger)logoLen] : nil;
    dispatch_sync(dispatch_get_main_queue(), ^{
        [selfLabel release];
        selfLabel = label;
        [techLabel release];
        techLabel = tLabel;
        [customBrandLogo release];
        customBrandLogo = nil;
        if (pngCopy) {
            customBrandLogo = [[NSImage alloc] initWithData:pngCopy];
            if (customBrandLogo) {
                [NSApp setApplicationIconImage:customBrandLogo];
            }
        }
        chat = [[RMMChatController alloc] initWithTitle:wTitle logo:customBrandLogo];
    });
    [wTitle release];
    [pngCopy release];
}
void rmmBannerOpen(const char *text) {
    NSString *msg = [[NSString alloc] initWithUTF8String:text ? text : "Remote session active"];
    if (!msg || !msg.length) {
        [msg release];
        msg = [@"Remote session active" copy];
    }
    dispatch_async(dispatch_get_main_queue(), ^{
        if (sessionBannerWindow) {
            [sessionBannerWindow orderOut:nil];
            [sessionBannerWindow release];
            sessionBannerWindow = nil;
        }
        NSScreen *screen = [NSScreen mainScreen];
        NSRect vf = screen ? screen.visibleFrame : NSMakeRect(0, 0, 1280, 720);
        CGFloat w = 176.0, h = 24.0;
        CGFloat x = vf.origin.x + (vf.size.width - w) / 2.0;
        CGFloat y = NSMaxY(vf) - h - 6.0;
        NSWindow *win = [[NSWindow alloc] initWithContentRect:NSMakeRect(x, y, w, h)
            styleMask:NSWindowStyleMaskBorderless backing:NSBackingStoreBuffered defer:NO];
        win.opaque = NO;
        win.backgroundColor = [NSColor clearColor];
        win.hasShadow = YES;
        win.ignoresMouseEvents = YES;
        win.level = NSStatusWindowLevel;
        win.releasedWhenClosed = NO;
        win.collectionBehavior = NSWindowCollectionBehaviorCanJoinAllSpaces | NSWindowCollectionBehaviorStationary | NSWindowCollectionBehaviorFullScreenAuxiliary;

        NSView *pill = [[[NSView alloc] initWithFrame:NSMakeRect(0, 0, w, h)] autorelease];
        pill.wantsLayer = YES;
        pill.layer.cornerRadius = 12.0;
        pill.layer.backgroundColor = [NSColor colorWithSRGBRed:0.094 green:0.094 blue:0.102 alpha:0.82].CGColor;
        pill.layer.borderWidth = 1.0;
        pill.layer.borderColor = [NSColor colorWithWhite:1.0 alpha:0.14].CGColor;

        NSTextField *lbl = [[[NSTextField alloc] initWithFrame:NSMakeRect(0, 4, w, 16)] autorelease];
        lbl.stringValue = msg;
        lbl.alignment = NSTextAlignmentCenter;
        lbl.editable = NO;
        lbl.selectable = NO;
        lbl.bordered = NO;
        lbl.drawsBackground = NO;
        lbl.textColor = [NSColor colorWithSRGBRed:0.92 green:0.92 blue:0.94 alpha:1];
        lbl.font = [NSFont systemFontOfSize:11.5 weight:NSFontWeightMedium];
        [pill addSubview:lbl];

        win.contentView = pill;
        [win orderFront:nil];
        sessionBannerWindow = win;
    });
    [msg release];
}
void rmmBannerClose(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (sessionBannerWindow) {
            [sessionBannerWindow orderOut:nil];
            [sessionBannerWindow release];
            sessionBannerWindow = nil;
        }
    });
}
void rmmApprovalPrompt(const char *title, const char *message, const void *logoData, int logoLen, int timeoutSec) {
    NSString *wTitle = [[NSString alloc] initWithUTF8String:title ? title : "Remote access request"];
    if (!wTitle || !wTitle.length) {
        [wTitle release];
        wTitle = [@"Remote access request" copy];
    }
    NSString *wMsg = [[NSString alloc] initWithUTF8String:message ? message : "A technician is requesting remote desktop access to this computer."];
    if (!wMsg || !wMsg.length) {
        [wMsg release];
        wMsg = [@"A technician is requesting remote desktop access to this computer." copy];
    }
    NSData *pngCopy = (logoData && logoLen > 0) ? [[NSData alloc] initWithBytes:logoData length:(NSUInteger)logoLen] : nil;
    dispatch_async(dispatch_get_main_queue(), ^{
        if (approvalController) {
            // Break NSTimer -> target retain cycle and dismiss any prior dialog before releasing.
            [approvalController.timer invalidate];
            approvalController.timer = nil;
            [approvalController.window orderOut:nil];
            approvalController.finished = YES;
            [approvalController release];
            approvalController = nil;
        }
        NSImage *img = pngCopy ? [[[NSImage alloc] initWithData:pngCopy] autorelease] : nil;
        if (img) {
            [NSApp setApplicationIconImage:img];
        }
        approvalController = [[RMMApprovalController alloc] initWithTitle:wTitle message:wMsg logo:img timeoutSec:timeoutSec];
    });
    [wTitle release];
    [wMsg release];
    [pngCopy release];
}
void rmmApprovalCancel(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (approvalController) {
            [approvalController finishWithCode:4];
            [approvalController release];
            approvalController = nil;
        }
    });
}
void rmmChatAppend(const char *text, int role) {
    // Copy before dispatching; the caller frees its C string immediately.
    NSString *value = [[NSString alloc] initWithUTF8String:text];
    dispatch_async(dispatch_get_main_queue(), ^{ if (value) [chat append:value role:role]; });
    [value release];
}
void rmmChatClose(void) {
    dispatch_async(dispatch_get_main_queue(), ^{
        if (permissionAlert && chat.window.attachedSheet) {
            [chat.window endSheet:chat.window.attachedSheet returnCode:NSModalResponseCancel];
        }
        [chat.window orderOut:nil];
        [chat release];
        chat = nil;
    });
}

// The technician's clipboard, pushed into this Mac's pasteboard so a paste in
// the remote session produces what they copied on their own machine. Declaring
// a new owner is required before writing: a pasteboard's contents belong to
// whoever cleared it last, and writing without clearing is ignored.
int rmmSetClipboard(const char *text) {
    NSString *value = [[NSString alloc] initWithUTF8String:text];
    if (!value) return 0;
    __block BOOL written = NO;
    void (^writeClipboard)(void) = ^{
        NSPasteboard *board = [NSPasteboard generalPasteboard];
        [board clearContents];
        written = [board setString:value forType:NSPasteboardTypeString];
    };
    if ([NSThread isMainThread]) writeClipboard();
    else dispatch_sync(dispatch_get_main_queue(), writeClipboard);
    [value release];
    return written ? 1 : 0;
}

// The endpoint's clipboard, read for mirroring to the technician. Returns a
// copy the caller frees; NULL when there is no text (an image, or empty).
char *rmmReadClipboard(void) {
    __block char *out = NULL;
    dispatch_sync(dispatch_get_main_queue(), ^{
        NSString *value = [[NSPasteboard generalPasteboard] stringForType:NSPasteboardTypeString];
        if (!value) return;
        const char *utf8 = [value UTF8String];
        if (utf8) out = strdup(utf8);
    });
    return out;
}
