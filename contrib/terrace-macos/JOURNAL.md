# Terrace for macOS development journal

## 2026-12-22

Added the Swift 6 package, native windows and settings, notification bridge,
and local bundle builder against Terrace v1.3.1. Keeping the integration in
the app lets existing servers work without a web client update.

The web client puts the all-project attention count in the Tasks sidebar
and document title. Its notifications carry a request tag. The app retains
the page's click handler and uses the matching live thread event to build a
fallback link for a closed or reloaded page.

One clean arm64 build with Apple Swift 6.4.4 passed all six tests, including
a nonpersistent WebKit page with simulated socket messages. The test, release
and bundle logs contained no warnings or errors. The release bundle passed
plist validation and strict ad-hoc signature verification. The checks did
not exercise interactive sign-in, file dialogs or macOS notification delivery.

## 2026-12-22 · Sign-in and rebuild checks

Kept same-window HTTP and HTTPS links inside WebKit when the current top-level
page is already on another HTTP or HTTPS origin. This covers gateway links to
a second identity provider. External popups still open in the browser. Added
support for embedded srcdoc pages and preserved the web view on profile renames.

One Swift 6.4.4 run passed all eight tests, including the new routing cases.
Two consecutive arm64 bundle builds passed verification. The second build
removed test markers from the app and icon set while retaining a sibling
marker in the build directory. All three logs had zero warnings or errors.
Live sign-in and interactive profile renaming remain untested.
