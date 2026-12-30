# Linear layers

Run `omnipositor layers plan.yaml --out edit --raw --movie --ffmpeg PATH`
for numbered PNGs, linear colour PFMs and silent H.264. Add `--hevc` for
VideoToolbox. Movies need even dimensions and an absolute `--ffmpeg` path.
Use a new directory. A successful run ends with render.json containing
input and PNG hashes and frame times. Use `--dry-run` to check inputs.

```yaml
version: 1
width: 960
height: 540
fps: 24
from: 0
to: 360
print: {exposure: 2.3, knee: 0.75, top: 8}
light-table: coast-road.numbers.tsv
layers:
  - name: land
    frames: bigsur-bg/frame-%04d.pfm
    scale-fit: cover
  - name: cabin
    sky: cabin-sky.pfm
    sun: cabin-sun.pfm
    matte: cabin-sky-matte.png
  - name: driver
    frames: driver-sun/frame-%04d.pfm
    sky-frames: driver-sky/frame-%04d.pfm
    matte-frames: driver-sun/matte-%04d.png
    region: [190, 40, 420, 460]
  - name: glass
    add: glass-glare.pfm
    weight: 0.15
```

Paths are relative to the plan. The range includes from and excludes to.
Use one decimal placeholder per sequence. The crop is x, y, width, height
in full-frame pixels from the upper left. Cover scales uniformly with a
centred nearest-neighbour crop. All planes in a layer share the same size.
The optional --srgb switch allows opaque PNG colour inputs and decodes
their transfer curve. Grayscale PNG masks are always linear.

Supply tab-separated seconds, sun, red, green and blue in that order.
The header is optional. Times must increase and span all frame times.
Gains interpolate linearly at index divided by fps. Sun ranges from zero
to one and the colour gains are nonnegative. Without a table all are one.

Stills are cached. For split sequences, frames carries sun and sky-frames
carries sky. A lone frames source is already lit unless light is sun or
sky, which applies that gain. An ordinary layer covers the image beneath
by its mask or fully when omitted. Set premultiplied to true for colour
that already includes coverage. Add sums weighted light. Exposure is in
stops and development runs once after the last layer.

## What changes with the light

Two fixed passes can change the strength of a fixed sun and tint a fixed
sky. Moving shadow boundaries, changing reflections and occlusion between
independent passes require new renders. Use matching cameras and samples.
Keep the cabin and driver separate. A driver pass can keep cabin surfaces
as marked backdrops to preserve occlusion and bounced light.

## Reference

TestLayers uses the small set in cmd/omnipositor/testdata/layers. The
whole reference is an ordinary CPU draw at 32 by 24 with four rays per
axis and raw output. The two film draws used the same set at frame zero
with --region 9,6,14,12 and --light-group sun or sky. A constant 0.1
linear plate replaces the sky. CompareRaw checks each channel before
development with a tolerance of 0.00001 including mask quantization.
