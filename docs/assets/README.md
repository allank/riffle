# Riffle artwork

| File | Use |
| --- | --- |
| `logo.svg` | Logo mark (128 × 128 viewBox, transparent background). Used at the top of the project README. |
| `social-preview.svg` | Editable source for the GitHub social preview. |
| `social-preview.png` | 1280 × 640 export of `social-preview.svg`, for upload under **Settings → General → Social preview**. |
| `GITHUB-SETTINGS.md` | Ready-to-run commands for the About description, topics and social preview. |

The mark is a fanned stack of notes with one highlighted passage: Riffle
flips through the vault and hands an agent the one passage it needs. It is
plain geometry with no text, so it renders the same everywhere.

Palette: ink `#1B2333`, background `#141B29`, back pages `#5B6B8C` and
`#8394B8`, paper `#FBF8F1`, text lines `#B9C1D0`, highlight `#F2A93B`.

## Regenerating `social-preview.png`

The preview's text uses the system sans-serif stack
(`-apple-system, Helvetica Neue, Helvetica, Arial`), so the PNG depends on
the fonts of the machine that renders it. Render the SVG at exactly
1280 × 640 with any SVG renderer, for example:

```bash
rsvg-convert -w 1280 -h 640 docs/assets/social-preview.svg -o docs/assets/social-preview.png
```

The committed PNG was rendered with macOS Quick Look (`qlmanage`), which
only produces square thumbnails: the SVG was wrapped in a 1280 × 1280
canvas, offset 320 px down, rendered with `qlmanage -t -s 1280`, then
centre-cropped with `sips --cropToHeightWidth 640 1280`.
Keep the PNG under 1 MB (GitHub's limit for social previews).
