// Package macwin shows a memors-mcp server's pages in native macOS windows
// (NSWindow + WKWebView), on the AppKit run loop the menu bar already
// runs, shown as the tabs of one window; the app is in the Dock while one is
// open. It is a small Objective-C shim (macwin_darwin.m); navigation rules
// live in Go (internal/webpolicy). macOS only.
package macwin
