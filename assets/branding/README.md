# Homelab Builder — Brand assets

Approved concept A: a terminal resting on layered infrastructure, surrounded by an open cloud. The terminal represents CLI automation, the layers represent provisioning, and the cloud represents local and future cloud providers.

## Files

| File | Usage |
|---|---|
| icon.svg | Transparent standalone symbol for dark backgrounds |
| icon-light.svg | Standalone symbol for light backgrounds |
| logo.svg | Transparent stacked icon and wordmark for dark backgrounds |
| logo-light.svg | Stacked logo for light backgrounds |
| cover.svg | 1600 × 900 (16:9) project card cover |
| cover.png | Raster fallback for the project card |
| icon.png | Transparent raster icon (1000 px wide) |
| logo.png | Transparent raster logo (1120 px wide) |

SVGs are standalone vector artwork, with wordmark glyphs outlined as paths rather than dependent on an installed font. Use these as the source of truth; PNGs are exports.

## Colors

| Token | Hex | Usage |
|---|---|---|
| Deep Ink | `#09191C` | Dark background |
| Warm Cream | `#FCE7BF` | Cloud, terminal, wordmark |
| Sage | `#9EAF7C` | Lower infrastructure layers |
| Ember | `#FF9D32` | Top infrastructure layer |

Light-background variants use Deep Ink for the wordmark and outline, darker sage `#66784D` and darker ember `#C9600D` for contrast.

## Typography

The vector wordmark uses Montserrat Bold for HOMELAB and Montserrat Regular for BUILDER, with wide spacing. The lettering is outlined in the SVG so no font must be loaded.

## Visual direction

- Keep the cloud open at the bottom and the terminal centered over the platform.
- Preserve the three layers, orange above two sage layers.
- Maintain clear space around the mark and do not stretch or recolor it inadvertently.
- Use the light-background assets on light surfaces; keep the dark cover artwork intact in both website themes.
- The icon contains no Kubernetes or cloud-provider logo.

## Provenance and implementation

These assets are a hand-built SVG recreation of the approved AI-generated concept A. The shapes and palette are vector approximations, not a pixel-exact trace. The cover is a new composition using that same mark.

Keep this directory in the Homelab Builder repository as the canonical brand source. Copy the required assets into other projects rather than depending on raw GitHub URLs. The cover uses a 16:9 aspect ratio; verify the actual card's dimensions before cropping.
