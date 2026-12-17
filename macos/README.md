# Ccdad.app

The macOS menu-bar app and its widget. `macos/build.sh` builds it into
`dist/Ccdad.app`, ad-hoc signed, with a universal `ccdad` inside; see the
script's header for its options and `macos/devapi` for running a debug build
without a daemon.

## Identifiers

Without `macos/Local.xcconfig` (see `Local.xcconfig.example`) the app builds
as `local.ccdad.dev.ccdad` and the widget as `local.ccdad.dev.ccdad.widget`,
so a development build never shares a bundle identifier with an installed
release.

## LaunchServices

Every copy of the app that LaunchServices knows about claims the `ccdad://`
scheme and offers its widget, whatever its bundle identifier. A copy becomes
known when Xcode builds it, when it is launched, or when Spotlight indexes it,
and it stays known until it is unregistered. Unregistering needs the bundle
on disk: once its directory is deleted, `lsregister -u` on the old path does
nothing, and the stale record keeps competing with the installed app for
`ccdad://` links.

So, from the checkout that built it and before deleting that checkout:

    macos/build.sh --unregister [dist-dir]

quits every process running from `dist-dir/Ccdad.app` and from the Xcode
products under `macos/build`, then unregisters each of those apps. A build
already unregisters the Xcode product it copies from, which is never launched,
though Spotlight may register it again. If you turned on Launch at Login in a
development build, turn it off from that build first: the login item it
registered is not a LaunchServices record and `--unregister` leaves it.

To see what is registered:

    /System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -dump | grep -E '^path: .*Ccdad'

A record whose path no longer exists can still be removed: create an empty
directory at that exact path (without the `(0x...)` the dump prints after it),
run `lsregister -u` on it, then delete the directory.
