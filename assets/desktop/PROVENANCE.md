# Desktop icon provenance

Every icon under `assets/desktop/` was produced by one pipeline: an image generator drew the
source pictures, one seed per picture was picked by eye (the review step the
generator's licence asks for), and deterministic steps cut, outlined, fitted, resized, composited
and packed them. No shape was drawn by hand or in code; code only cuts, scales, lays the
generated pieces together and packs them. The identity follows the mascot in
`assets/ccdaddy.png`: the salmon block "daddy" with a hat, angry brows and a moustache.

## Generator

| Field | Value |
| --- | --- |
| Model | FLUX.3 Image Klein (`black-forest-labs/flux-3-image-klein`) |
| Revision | `1755314e2216b2a2c5cc0dd899d4e49ee3404d2c` |
| Steps | 16 (distilled; no guidance, no negative prompt, no reference image) |
| Precision | bfloat16 on CUDA |
| Runtime | diffusers `7ecb1e1b4fe5`, torch 2.14.0+cu126 / 2.14.0+cu130 |
| Licence | FLUX Kommunity License v1.0, commercial use of outputs: outputs only, for a Qualifying User (gross annualized revenue incl. affiliates < US$5M); outputs reviewed for unlawful or infringing content before distribution, or content filters in use; AI-generation disclosure where the law requires; no commercial fine-tuning, distillation or redistribution of the weights; licence revocable on notice (sections 2, 4, 8) |

The same seed and inputs reproduce the same bytes on one device class, not across devices, so
each source records the GPU that drew it.

## Sources

| Picture | Seed | Size | GPU | sha256 |
| --- | --- | --- | --- | --- |
| app icon | 2 | 1024x1024 | NVIDIA L40S | `5903218b73daa8ed70726f07843ff090520722b552200fc6abe56547312ba1d1` |
| colour tray figure (ok) | 2 | 768x768 | NVIDIA L40S | `97dcabed51e03537f089f0e1a537d38b9f39be27c1694a1ca48669f0fb59961b` |
| colour badge: switching | 3 | 768x768 | NVIDIA GeForce RTX 4090 | `c6a445ebe34a538677cdeaec22ab01f6c4de6c3341abab822101a84d96b44e44` |
| colour badge: warn | 5 | 768x768 | NVIDIA L40S | `406338a3f80161507cc7ac5e659f60c70ac1d41020fed02e0a0f28dda56fa69c` |
| colour badge: error | 6 | 768x768 | NVIDIA L40S | `4331236e95abc89541becb9831aefad72a1074128f062020b6c7a25425b89f96` |
| template figure (ok) | 2 | 768x768 | NVIDIA L40S | `b05e58040287c35613e5921f3364d08e7b5ab68905b011686e0023fc12fc7886` |
| template badge: switching | 2 | 768x768 | NVIDIA L40S | `08808373132db4a4ab55140c3e1b86898be61c53b9d20099daee6be77fd054f9` |
| template badge: warn | 5 | 768x768 | NVIDIA L40S | `9e6ebce6fcff10dc005276597bd9ba8581163230f4c7c74f88442fea1a553154` |
| template badge: error | 3 | 768x768 | NVIDIA L40S | `f5949fd14ec74f6ae57f3ed7c2c3f09d48818def545fbbd60af6797185faa11c` |

Prompts, exactly as recorded with each picture:

- **app icon**: A macOS app icon: one rounded-square tile in very dark charcoal grey with a faint warm amber glow, the tile filling most of the frame; on the tile, large and centred, a chunky pixel-art mascot: a square salmon-pink block creature with a flat top, four short square block legs underneath, two small square black eyes under angry slanted black eyebrows, a thick black pixel moustache, and a small black flat-brimmed pork-pie hat. flat vector app icon, crisp hard pixel edges, flat colours, no gradients on the creature, no text, no letters, centred, isolated on a plain pure white background with empty white margin all around
- **colour tray figure (ok)**: The face and body of a chunky pixel-art mascot: a square salmon-pink block creature with a flat top, four short square block legs underneath, two small square black eyes under angry slanted black eyebrows, a thick black pixel moustache, and a small black flat-brimmed pork-pie hat, filling most of the frame, alone, no badge. tiny tray status icon, bold simple shapes, thick dark charcoal outline around everything, flat colours, crisp hard edges, readable at very small size, no text, no letters, centred, isolated on a plain pure white background
- **colour badge: switching**: A single badge filling the frame: two thick bold blue arrows, one above the other, the upper pointing right and the lower pointing left, nothing else. tiny tray status icon, bold simple shapes, thick dark charcoal outline around everything, flat colours, crisp hard edges, readable at very small size, no text, no letters, centred, isolated on a plain pure white background
- **colour badge: warn**: A single badge filling the frame: an amber yellow warning triangle with a bold black exclamation mark, nothing else. tiny tray status icon, bold simple shapes, thick dark charcoal outline around everything, flat colours, crisp hard edges, readable at very small size, no text, no letters, centred, isolated on a plain pure white background
- **colour badge: error**: A single badge filling the frame: a round bright red disc with a bold thick black X cross, nothing else. tiny tray status icon, bold simple shapes, thick dark charcoal outline around everything, flat colours, crisp hard edges, readable at very small size, no text, no letters, centred, isolated on a plain pure white background
- **template figure (ok)**: The silhouette of a chunky square block creature filling most of the frame: flat top, four short square block legs, wearing a small flat-brimmed pork-pie hat, with two square white eye holes and a white moustache cut out of the black body, alone, no badge. minimal solid black glyph icon, pure black shapes only, no grey, no shading, no outline-only strokes, bold thick simple shapes readable at 18 pixels, no text, no letters, centred, on a plain pure white background
- **template badge: switching**: A single badge filling the frame: two thick bold solid black arrows, one above the other, the upper pointing right and the lower pointing left, nothing else. minimal solid black glyph icon, pure black shapes only, no grey, no shading, no outline-only strokes, bold thick simple shapes readable at 18 pixels, no text, no letters, centred, on a plain pure white background
- **template badge: warn**: A single badge filling the frame: a solid black warning triangle with a bold white exclamation mark knocked out of it, nothing else. minimal solid black glyph icon, pure black shapes only, no grey, no shading, no outline-only strokes, bold thick simple shapes readable at 18 pixels, no text, no letters, centred, on a plain pure white background
- **template badge: error**: A single badge filling the frame: a solid black disc with a bold white X cross knocked out of it, nothing else. minimal solid black glyph icon, pure black shapes only, no grey, no shading, no outline-only strokes, bold thick simple shapes readable at 18 pixels, no text, no letters, centred, on a plain pure white background

## Step 1: cut, outline, fit

The maintainer's private asset pipeline (commit `8986f289574d`, icon-set stage
`make_icon_set.py`, sha256
`004f9bd61966a0dfe52721959f5cac863151cb9c56f3640cb2e428f4809158b8`)
cut each picked picture off its flat white ground and fitted it into a square:

- `app`: box 1024 px, pad 0.0977, ground cut from the border, outline `#141416` to 1.2% of the figure height.
- `tray-colour`: box 512 px, pad 0.0300, ground cut from the border, outline `#1b1b1f` to 4.0% of the figure height.
- `tray-mono`: box 512 px, pad 0.0300, ground unmixed (black held at its share of alpha, enclosed white made transparent), floor 24.

The app box with pad 0.0977 leaves the 824 px rounded-square body of the macOS icon grid
inside a 1024 px canvas. Fitted results (sha256):

- `app/app.png`: `b6bc5e7b4c801ac7d6639359af3b747d1307a5a49ceea3586aab57de330e0c02`
- `tray-colour/b_error.png`: `ea96850e51523b16aa7060bcb5bc870ce970e46c33b8873809d2223b2c6b572a`
- `tray-colour/b_switching.png`: `a8a40a01cfc8cdafbb7cd0415ca497830f6205f5207b171ec02b37ff85c108ce`
- `tray-colour/b_warn.png`: `c8670f13e59b15ded8b5c3b7831e4b9a65835849fe94bfd17814d97c13537588`
- `tray-colour/ok.png`: `f1a0017f9bdd87682afab698f064c76ca98783764c9b477946cf87229883384e`
- `tray-mono/b_error.png`: `9e428e78562b6169084d405300bf04e3741f333611d3237964982740cb440090`
- `tray-mono/b_switching.png`: `8a7b85eeb8f3fb641ebad8580d75ed69ea6824d714617f4b1ec627b8b9610508`
- `tray-mono/b_warn.png`: `3ee3e34c0f824f54b6e33a71ed95b2bf505df39ecd72fc4f8628f1d4afcb2b7a`
- `tray-mono/ok.png`: `8de748ea2a4e3a50e5488e8bb26857526e2e0c3cd1231f5b6f4469dbb359f6db`

## Step 2: sizes, states, packing

Pillow 12.3.0, `Image.resize` with `LANCZOS` (Pillow premultiplies alpha for RGBA), PNGs saved
with `compress_level=9`, `optimize=False` and no metadata.

- `app/app-1024.png` is the fitted app master; `app-{16..512}.png` are resized from it.
- Tray states share one figure. `ok` is the figure alone. `switching`, `warn` and `error` lay
  their badge, resized to `round(0.56 * size)` px, flush in the bottom-right corner, and cut a
  knockout gap of `max(1, round(size / 18))` px out of the figure under it (the badge alpha
  dilated by a square `MaxFilter`), so the badge reads as its own shape in one colour.
- macOS templates (`*-template@1x.png` 18 px, `@2x` 36 px) keep only alpha: RGB is 0 everywhere,
  and alpha goes through a linear contrast ramp (48 or less clear, 176 or more opaque) so the
  18 px glyphs keep hard edges.
- `.ico` files hold one PNG-compressed 32-bit entry per size, smallest first, written by a
  plain ICONDIR/ICONDIRENTRY packer: `app.ico` 16, 24, 32, 48, 64, 128, 256; tray `{state}.ico`
  16, 20, 24, 32.
- `app.icns`: an iconset of `icon_{16,32,128,256,512}x{same}.png` and their `@2x` (32 to 1024 px,
  the 1024 px member being the master itself), packed with `iconutil -c icns app.iconset -o app.icns`
  on macOS 26.6.2.

Running step 2 twice, `iconutil` included, gave byte-identical files.

## Outputs (sha256)

| File | sha256 |
| --- | --- |
| `app/app-1024.png` | `89225eebc280ca2f821edc90f5dea47ed9496e5655c92d3f3b8d13d1cf76def1` |
| `app/app-128.png` | `e676f383e8eb2f73cfa6b5cd9d1b4af5e8e1731e2b6219b0b589765a346f03a3` |
| `app/app-16.png` | `767ed4e915894e41a65cc0899eaa3c4a1d47351dff14a396d98d3f1a678c2087` |
| `app/app-256.png` | `19297ce75e2d7bb801dc686bafd2a9d3ec8bde36517167f553b045ca18e5f7bb` |
| `app/app-32.png` | `d906a832b90ba84c214d8547c36b1266b64bf67c593c7d4ebb4d581588da1bad` |
| `app/app-48.png` | `b4e7cda4dcaa7d380b798a37f2d7969fe78835fb9e98a8f803e6490cdb84e713` |
| `app/app-512.png` | `2c77a6c81aaae9c50eaabd1904161e447b1205e6ef82551b3d154298fe9de4e5` |
| `app/app-64.png` | `a40754ba73ad4050eff3b8772cbb7eb2b58c5eeea4ce4751ed84fe702941ca86` |
| `app/app.icns` | `0cadfc847251415dd58c5f5f1ce2a9b549a8dcd550185476c0d79f7a5e3e7144` |
| `app/app.ico` | `0d1bf80a38d83145c31fe3548eabd9652f2fc33a3514de5e009f6dcdfb09b7b3` |
| `tray/error-22.png` | `f5328e7ec32cde87d29156c36d51dfaad352dc9ee93a98ce61aa71b66606b1e6` |
| `tray/error-44.png` | `d45445c998647ede9e55baab032767da4771a7aa17c0ad9ea6c2b0f6a8bf7bac` |
| `tray/error-template@1x.png` | `211c0cd65bcf655db48d49526541b2a82e73387a887d23a170f10f4afeb3309d` |
| `tray/error-template@2x.png` | `0ade336602cc4a9b3d22d283f16fcefe17cb55078209ad4e217001eaefffa0f7` |
| `tray/error.ico` | `d873924c4c782cf1e9b1eb79fa0668cf7893f73eec3de0b9d84b04cda7dcae13` |
| `tray/ok-22.png` | `ba846bc8cf6a4334dfe6c34bf8ae77aa02c5e77bab61f9fe60a41289ba1af454` |
| `tray/ok-44.png` | `1b0c865dd0de1cc70877c9ac1d328fa9e560a0846b65dd896625caa3ad8cb3a6` |
| `tray/ok-template@1x.png` | `c6206fa046cb1e28f01f14de3ac8fd6f987371e9311ae00a29b793c4b968fabc` |
| `tray/ok-template@2x.png` | `f6dcc7cf568157444c813ee1d9128a13736639af8942b68c067464705bc07676` |
| `tray/ok.ico` | `3fb0285d0e607e668cd05033f94915097f46a0ff58487c49bcd113139879e827` |
| `tray/switching-22.png` | `5c117201ab629c791562c2bb09d8381d77152a1c6f75bf9cb0ad0a5ee898603d` |
| `tray/switching-44.png` | `4e7a7e136efcc394f5714bc9e3d4deaf5542a1c8bb3293ddf7453922578a157d` |
| `tray/switching-template@1x.png` | `d5f6434f67bc5f64fdfbbdd2025f2a3e4c262062a4583c652d4c3267d65e3135` |
| `tray/switching-template@2x.png` | `a23a237fa2ae8658631c972475c40405bac5c95fa2d784e51f1b34ab2fd9bd5d` |
| `tray/switching.ico` | `b225f74970bf9dfe9aaa59f91cf96dd5186c6156a5dc534fcee9ecff54fe8dff` |
| `tray/warn-22.png` | `0954ad52a2f39137a47c6dfc31ca2821142b63b00e8583c7a503977f102520ad` |
| `tray/warn-44.png` | `c8b398811b2d0c3d33f4e8deadba1b35e5a2ad3d9516f3e7625f99e3ef1f3b3c` |
| `tray/warn-template@1x.png` | `98a2f34e18f0701336f86aa1155370a2bb5d9709312658eb358099146d10f6c0` |
| `tray/warn-template@2x.png` | `cda170671416c365ce6c8716c897b2bce5ab64d11279b2242d765c703eab32ca` |
| `tray/warn.ico` | `9e32467fc2ad88a727bb9c2e7593ff70f5639bcd06df79f1a32cc71d55b057c1` |
