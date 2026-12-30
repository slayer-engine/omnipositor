![Omnipositor — The compositor for Slayer.](doc/media/banner.png)

_A Moonlake frame from Omnipositor’s CPU pipeline, with mist, light beams, and reflections over the water._

# Omnipositor

**[Linear layers](LAYERS.md)** · **[Slayer set adapter](SCENE.md)** · **[Profiling](PROFILE.md)** · **[Package map](PACKAGE.md)** · **[Slayer engine](https://github.com/slayer-engine/slayer)**

Omnipositor (`github.com/slayer-engine/omnipositor`) combines layers into
finished frames. It provides a [Slayer set adapter](SCENE.md) and a separate
pipeline for Moonlake.

## Slayer sets

`scene PLAN --out NEW-DIRECTORY` composites a full-resolution scenery
plate with foreground transport. The plan chooses foreground resolution
and how often to refresh the plate. Reusing it freezes surface geometry
and lighting. Use `--reference` to draw the whole scene every frame.
See the [scene plan and supported inputs](SCENE.md).

## Moonlake

`stretch --from FRAME --to FRAME --settings FILE --out DIR --png`
processes a half-open frame range. The CPU pipeline runs cues, lighting,
ocean, matte, mist and development without writing intermediate images.
It verifies frame identity and PNG bytes before resuming existing output.

`--encode FILE --ffmpeg /absolute/path/to/ffmpeg` writes HEVC. The
encoder produces silence and refuses an enabled song setting.
`--experimental-gpu` uses Metal for selected layers and supports encoding
only. `--experimental-gpu-ocean` also uses the experimental Metal ocean.
`--trace FILE` records elapsed stage times including CPU and transfer
work. It does not measure GPU execution time.

Check `omnipositor scene --help` and `omnipositor stretch --help` for
options. The Moonlake settings resolve input paths relative to the
settings file. Use [Azazel](https://github.com/slayer-engine/azazel) for scheduled rendering.

## Slayer engine ecosystem

Omnipositor is part of the `slayer-engine` suite of Go modules:

- **[slayer](https://github.com/slayer-engine/slayer):** ray tracer, scene
  staging, CPU and Metal renderers, and CLI.
- **[scrith](https://github.com/slayer-engine/scrith):** foundation library
  for geometry, materials, spectral radiance, physics, and Metal bridge.
- **[manufactory](https://github.com/slayer-engine/manufactory):** procedural
  models, plants, creatures, buildings and checked recipes.
- **[ninjafilm](https://github.com/slayer-engine/ninjafilm):** photographic
  film stocks and darkroom development.
- **[assets](https://github.com/slayer-engine/assets):** shared sets, models,
  rigs, icons and golden test data.
- **[ferruccio](https://github.com/slayer-engine/ferruccio):** native macOS
  scene editor and interactive viewport on Apple silicon.
- **[azazel](https://github.com/slayer-engine/azazel),
  [slash](https://github.com/slayer-engine/slash),
  [grissom](https://github.com/slayer-engine/grissom),
  [tooling](https://github.com/slayer-engine/tooling):** render queue,
  interactive shell, terrain server and shared test auditing.

## License

Apache License 2.0.
