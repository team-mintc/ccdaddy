# Desktop icons

Icons for the desktop shells: the app icon and the tray / menu-bar status icon in
four states. How each file was made, with hashes, is in
[PROVENANCE.md](PROVENANCE.md). The paths below are a contract other parts of the
tree build against; do not rename them.

## App icon (`app/`)

| File | Purpose |
| --- | --- |
| `app-1024.png` | Master, 1024 px RGBA. A dark rounded-square tile on the macOS icon grid (824 px body) with transparent margin |
| `app-16.png` … `app-512.png` | The same at 16, 32, 48, 64, 128, 256 and 512 px, for Linux `hicolor` themes, `.desktop` files and anything that wants one size |
| `app.icns` | macOS app bundle icon (16 to 512 pt at @1x and @2x) |
| `app.ico` | Windows executable and shortcut icon (16, 24, 32, 48, 64, 128, 256 px) |

## Tray / menu-bar (`tray/`)

One figure in every state, so only the badge changes. A badge is cut out of the
figure with a transparent gap, so the states differ by shape and still read in a
single colour.

| State | Meaning | Badge |
| --- | --- | --- |
| `ok` | daemon running, accounts fine | none: the figure alone |
| `switching` | moving to another account | two opposing arrows |
| `warn` | an account is near its limit | warning triangle with `!` |
| `error` | daemon error or unreachable | disc with an `X` |

| File | Platform | Purpose |
| --- | --- | --- |
| `{state}-template@1x.png`, `{state}-template@2x.png` | macOS | Menu-bar template images, 18 px and 36 px, black plus alpha only. Mark them as templates (`NSImage.isTemplate`) so the system tints them for light, dark and highlighted menu bars |
| `{state}.ico` | Windows | Notification-area icon, 16, 20, 24 and 32 px, in colour |
| `{state}-22.png`, `{state}-44.png` | Linux | StatusNotifierItem icon at 22 px and 44 px (HiDPI), in colour |

The colour icons carry a dark outline around a light salmon figure. On a light panel
the outline draws the shape; on a dark panel the outline and the black hat fade into
it and the salmon body and the coloured badge carry the shape.
