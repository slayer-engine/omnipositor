package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/janearc/puzzlemouth/pzm"
	"github.com/janearc/puzzlemouth/verb"
	"github.com/slayer-engine/omnipositor/compare"
	"github.com/slayer-engine/omnipositor/develop"
	"github.com/slayer-engine/omnipositor/encoder"
	"github.com/slayer-engine/scrith/render/frame"
	"github.com/slayer-engine/slayer/interfaces/file"
	"github.com/slayer-engine/slayer/raw"
	"gopkg.in/yaml.v3"
)

// declareLayers registers the file-only linear compositor.
func declareLayers(t *pzm.Tool) {
	t.Verb("layers", verb.NoShort, "composite linear plates before development",
		"# layers\n\nlayers PLAN --out NEW-DIRECTORY [--raw] [--movie --ffmpeg PATH] [--hevc]\n\nRead back-to-front layers relative to PLAN. See LAYERS.md. Dry runs check all inputs.",
		"Example_layers", verb.NewFacts(verb.WritesTo("new directory of frames and receipt"), verb.LeavesAlone, verb.ThisMachine, verb.NoOne, verb.FullCPU), layersCommand,
		pzm.Value("out", verb.NoShort, "new output directory"),
		pzm.Switch("raw", verb.NoShort, "keep linear PFM frames"),
		pzm.Switch("movie", verb.NoShort, "encode a silent H.264 movie"),
		pzm.Switch("hevc", verb.NoShort, "use HEVC with --movie"),
		pzm.Value("ffmpeg", verb.NoShort, "absolute ffmpeg executable path for --movie"),
		pzm.Switch("srgb", verb.NoShort, "decode opaque sRGB PNG plates to linear RGB"))
}

type layerSpec struct {
	Name, Frames, Sky, Sun, Matte, Add, Light string
	SkyFrames                                 string `yaml:"sky-frames"`
	MatteFrames                               string `yaml:"matte-frames"`
	Fit                                       string `yaml:"scale-fit"`
	Weight                                    *float32
	Region                                    []int
	Premultiplied                             bool
}

type layerPlan struct {
	Version, Width, Height, From, To int
	FPS                              float64
	Print                            develop.Options
	Table                            string `yaml:"light-table"`
	Layers                           []layerSpec
}

type layerInput struct {
	dir    string
	srgb   bool
	cache  map[string]*frame.Frame
	hashes map[string]string
}

const (
	maxLayerPlanBytes  = 1 << 20
	maxLayerTableBytes = 16 << 20
	maxLayerCount      = 64
)

var framePattern = regexp.MustCompile(`%(0[1-9])?d`)

// readLayers rejects ambiguous sources and coordinate systems before opening output.
func readLayers(b []byte) (layerPlan, error) {
	p := layerPlan{Print: develop.DefaultOptions()}
	d := yaml.NewDecoder(bytes.NewReader(b))
	d.KnownFields(true)
	if err := d.Decode(&p); err != nil {
		return p, err
	}
	if d.Decode(new(any)) != io.EOF || p.Version != 1 || p.Width < 1 || p.Height < 1 || p.Width > encoder.MaxPixels/p.Height || !(p.FPS > 0 && p.FPS <= 240) || p.From < 0 || p.To <= p.From || p.To-p.From > encoder.MaxFrames || len(p.Layers) == 0 || len(p.Layers) > maxLayerCount || !(p.Print.Knee > 0 && p.Print.Knee < 1 && p.Print.Top > 1 && p.Print.Top <= math.MaxFloat32 && math.Abs(p.Print.Exposure) <= 100) || p.Print.Bloom != 0 || p.Print.White != 0 {
		return p, fmt.Errorf("layers: invalid plan, range or print curve")
	}
	names := map[string]bool{}
	for i, l := range p.Layers {
		bad := fmt.Errorf("layers: invalid source or region for layer %d (%s)", i, l.Name)
		if l.Name == "" || names[l.Name] {
			return p, bad
		}
		names[l.Name] = true
		if l.Region != nil {
			r := l.Region
			if len(r) != 4 || r[0] < 0 || r[1] < 0 || r[2] <= 0 || r[3] <= 0 || r[0] > p.Width-r[2] || r[1] > p.Height-r[3] {
				return p, bad
			}
		}
		if l.Fit != "" && l.Fit != "cover" || l.Matte != "" && l.MatteFrames != "" || l.Premultiplied && l.Matte+l.MatteFrames == "" {
			return p, bad
		}
		for _, pattern := range []string{l.Frames, l.MatteFrames, l.SkyFrames} {
			if pattern != "" && (strings.Count(pattern, "%") != 1 || !framePattern.MatchString(pattern)) {
				return p, bad
			}
		}
		switch {
		case l.Add != "":
			if l.Sky+l.Sun+l.Frames+l.SkyFrames+l.Light+l.Matte+l.MatteFrames != "" || l.Weight != nil && !(*l.Weight >= 0 && *l.Weight <= math.MaxFloat32) {
				return p, bad
			}
		case l.Weight != nil:
			return p, bad
		case l.Frames != "":
			if l.Sun+l.Sky != "" || l.Light != "" && (l.SkyFrames != "" || l.Light != "sun" && l.Light != "sky") {
				return p, bad
			}
		default:
			if l.Sun == "" || l.Sky == "" || l.SkyFrames+l.Light != "" {
				return p, bad
			}
		}
	}
	return p, nil
}

// layerLight interpolates at absolute frame times and never extrapolates.
func layerLight(p layerPlan, b []byte) ([][4]float32, error) {
	result := make([][4]float32, p.To-p.From)
	if p.Table == "" {
		for i := range result {
			result[i] = [4]float32{1, 1, 1, 1}
		}
		return result, nil
	}
	var rows [][5]float64
	for i, s := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		fields := strings.Split(strings.TrimSuffix(s, "\r"), "\t")
		if i == 0 && strings.Join(fields, " ") == "seconds sun red green blue" {
			continue
		}
		if len(fields) != 5 {
			return nil, fmt.Errorf("light-table: five columns required")
		}
		var row [5]float64
		for j, f := range fields {
			n, err := strconv.ParseFloat(f, 64)
			if err != nil || !(n >= 0 && n <= math.MaxFloat32) || j == 1 && n > 1 {
				return nil, fmt.Errorf("light-table: invalid value on row %d", i+1)
			}
			row[j] = n
		}
		if len(rows) > 0 && rows[len(rows)-1][0] >= row[0] {
			return nil, fmt.Errorf("light-table: times must increase")
		}
		rows = append(rows, row)
	}
	if len(rows) == 0 || rows[0][0] > float64(p.From)/p.FPS || rows[len(rows)-1][0] < float64(p.To-1)/p.FPS {
		return nil, fmt.Errorf("light-table: incomplete frame range")
	}
	at := 0
	for i := range result {
		t := float64(p.From+i) / p.FPS
		for rows[at][0] < t {
			at++
		}
		a, z := rows[max(0, at-1)], rows[at]
		u := 0.0
		if at > 0 {
			u = (t - a[0]) / (z[0] - a[0])
		}
		for j := range result[i] {
			result[i][j] = float32(a[j+1]*(1-u) + z[j+1]*u)
		}
	}
	return result, nil
}

// layerImage keeps only stills between frames. Masks are linear even with --srgb.
func (in layerInput) layerImage(name string, index int, mask bool) (*frame.Frame, error) {
	if name == "" {
		return nil, nil
	}
	key := fmt.Sprint(mask, ":", name)
	if v := in.cache[key]; v != nil {
		return v, nil
	}
	if index >= 0 {
		name = fmt.Sprintf(name, index)
	}
	path := name
	if !filepath.IsAbs(path) {
		path = filepath.Join(in.dir, path)
	}
	var v *frame.Frame
	var sum [32]byte
	switch filepath.Ext(path) {
	case ".pfm":
		if mask {
			return nil, fmt.Errorf("matte must be grayscale PNG")
		}
		f, digest, err := compare.ReadRawFile(path)
		if err != nil {
			return nil, err
		}
		v, sum = f, digest
	case ".png":
		if !mask && !in.srgb {
			return nil, fmt.Errorf("%s needs --srgb", name)
		}
		pic, digest, err := compare.ReadPNG(path)
		if err != nil {
			return nil, err
		}
		sum = digest
		v = frame.New(pic.Bounds().Dx(), pic.Bounds().Dy())
		linear := func(n uint32) float32 {
			x := float64(n) / 65535
			if x <= .04045 {
				return float32(x / 12.92)
			}
			return float32(math.Pow((x+.055)/1.055, 2.4))
		}
		for i := range v.Pix {
			r, g, b, a := pic.At(i%v.W, i/v.W).RGBA()
			if a != 65535 || mask && (r != g || g != b) {
				return nil, fmt.Errorf("invalid alpha or coloured mask in %s", name)
			}
			if mask {
				v.Pix[i].Cover = float32(r) / 65535
			} else {
				v.Pix[i] = frame.Pixel{R: linear(r), G: linear(g), B: linear(b)}
			}
		}
	default:
		return nil, fmt.Errorf("unknown image format %s", name)
	}
	in.hashes[name] = fmt.Sprintf("%x", sum)
	if index < 0 {
		in.cache[key] = v
	}
	return v, nil
}

// layerBlend places one source in full-frame coordinates before any print curve.
func (in layerInput) layerBlend(dst *frame.Frame, l layerSpec, i int, k [4]float32) error {
	x, y, w, h := 0, 0, dst.W, dst.H
	if l.Region != nil {
		x, y, w, h = l.Region[0], l.Region[1], l.Region[2], l.Region[3]
	}
	var planes [3]*frame.Frame
	for j, pair := range [][2]string{{l.Add + l.Sun, l.Frames}, {l.Sky, l.SkyFrames}, {l.Matte, l.MatteFrames}} {
		index := -1
		if pair[1] != "" {
			index = i
		}
		v, err := in.layerImage(pair[0]+pair[1], index, j == 2)
		if err != nil {
			return err
		}
		if v == nil {
			continue
		}
		if (l.Fit == "" && (w != v.W || h != v.H)) || j > 0 && (v.W != planes[0].W || v.H != planes[0].H) {
			return fmt.Errorf("%s: mismatched dimensions", l.Name)
		}
		planes[j] = v
	}
	base, sky, mask := planes[0], planes[1], planes[2]
	scale := min(float64(base.W)/float64(w), float64(base.H)/float64(h))
	gain := [3]float32{1, 1, 1}
	if l.Weight != nil {
		gain = [3]float32{*l.Weight, *l.Weight, *l.Weight}
	}
	if sky != nil || l.Light == "sun" {
		gain = [3]float32{k[0], k[0], k[0]}
	} else if l.Light == "sky" {
		gain = [3]float32{k[1], k[2], k[3]}
	}
	for row := range h {
		sy := min(base.H-1, int((float64(base.H)+(float64(2*row+1-h))*scale)/2))
		for col := range w {
			sx := min(base.W-1, int((float64(base.W)+float64(2*col+1-w)*scale)/2))
			j := sy*base.W + sx
			v := base.Pix[j]
			r, g, b := v.R*gain[0], v.G*gain[1], v.B*gain[2]
			if sky != nil {
				s := sky.Pix[j]
				r += s.R * k[1]
				g += s.G * k[2]
				b += s.B * k[3]
			}
			a, keep := float32(1), float32(0)
			if mask != nil {
				a = min(1, max(0, mask.Pix[j].Cover))
				keep = 1 - a
				if l.Premultiplied && a > 0 {
					a = 1
				}
			}
			if l.Add != "" {
				keep = 1
			}
			d := &dst.Pix[(y+row)*dst.W+x+col]
			d.R, d.G, d.B = r*a+d.R*keep, g*a+d.G*keep, b*a+d.B*keep
			absLayer := func(v float32) bool { return v >= -math.MaxFloat32 && v <= math.MaxFloat32 }
			if !(absLayer(d.R) && absLayer(d.G) && absLayer(d.B)) {
				return fmt.Errorf("%s: nonfinite light", l.Name)
			}
		}
	}
	return nil
}

// layersCommand streams one composite at a time and publishes the receipt last.
func layersCommand(c pzm.Call) error {
	out := c.Value("out")
	if len(c.Args()) != 1 || out == "" || !c.On("movie") && (c.On("hevc") || c.Given("ffmpeg")) {
		return fmt.Errorf("layers: give PLAN --out NEW-DIRECTORY and use codec flags with --movie")
	}
	if _, err := os.Lstat(out); !os.IsNotExist(err) {
		return fmt.Errorf("layers: output already exists or is inaccessible")
	}
	ffmpegPath := c.Value("ffmpeg")
	if c.On("movie") {
		if !filepath.IsAbs(ffmpegPath) {
			return fmt.Errorf("layers: --movie requires an explicit absolute --ffmpeg executable path")
		}
		resolved, err := filepath.EvalSymlinks(ffmpegPath)
		if err != nil {
			return fmt.Errorf("layers: resolve ffmpeg: %w", err)
		}
		info, err := os.Stat(resolved)
		if err != nil {
			return fmt.Errorf("layers: stat ffmpeg: %w", err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm()&0111 == 0 {
			return fmt.Errorf("layers: ffmpeg must be an executable regular file")
		}
	}
	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer cancel()
	path := c.Args()[0]
	data, err := readInput(ctx, path, maxLayerPlanBytes)
	if err != nil {
		return err
	}
	p, err := readLayers(data)
	if err != nil {
		return err
	}
	if c.On("movie") && (p.Width%2 != 0 || p.Height%2 != 0) {
		return fmt.Errorf("movie requires even dimensions")
	}
	in := layerInput{filepath.Dir(path), c.On("srgb"), map[string]*frame.Frame{}, map[string]string{}}
	var table []byte
	if p.Table != "" {
		name := p.Table
		if !filepath.IsAbs(name) {
			name = filepath.Join(in.dir, name)
		}
		table, err = readInput(ctx, name, maxLayerTableBytes)
		if err != nil {
			return err
		}
		in.hashes[p.Table] = fmt.Sprintf("%x", sha256.Sum256(table))
	}
	lights, err := layerLight(p, table)
	if err != nil {
		return err
	}
	var enc *encoder.Encoder
	cfg := encoder.Config{PreserveSize: true, FFmpeg: ffmpegPath, Output: filepath.Join(out, "animation.mp4"), Width: p.Width, Height: p.Height, FPS: p.FPS, FrameCount: len(lights), H264: !c.On("hevc")}
	hashes := map[string]string{}
	var times []float64
	start := time.Now()
	for n, k := range lights {
		if err := ctx.Err(); err != nil {
			return err
		}
		t := time.Now()
		i := p.From + n
		v := frame.New(p.Width, p.Height)
		for _, l := range p.Layers {
			if err := in.layerBlend(v, l, i, k); err != nil {
				return fmt.Errorf("frame %d: %w", i, err)
			}
		}
		if c.DryRun() {
			continue
		}
		if n == 0 {
			if err := os.Mkdir(out, 0755); err != nil {
				return err
			}
			if err := os.WriteFile(filepath.Join(out, "plan.txt"), data, 0644); err != nil {
				return err
			}
			if c.On("movie") {
				enc, err = encoder.New(ctx, cfg)
				if err != nil {
					return err
				}
				defer enc.Abort()
			}
		}
		img, err := develop.Develop([]*frame.Frame{v}, p.Print)
		if err != nil {
			return err
		}
		stem := fmt.Sprintf("frame-%06d", i)
		digest, err := file.SequencePNGHash(filepath.Join(out, stem+".png"), img)
		if err != nil {
			return err
		}
		hashes[stem+".png"] = fmt.Sprintf("%x", digest)
		if c.On("raw") {
			if err := raw.Write(filepath.Join(out, stem+".pfm"), v); err != nil {
				return err
			}
		}
		if enc != nil {
			if _, err := enc.WriteFrame(n, img); err != nil {
				return err
			}
		}
		times = append(times, time.Since(t).Seconds())
	}
	if c.DryRun() {
		_, err := fmt.Fprintf(c.Out(), "would composite frames [%d,%d) in %s\n", p.From, p.To, out)
		return err
	}
	if enc != nil {
		if err := enc.Close(); err != nil {
			return err
		}
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		return err
	}
	receipt, err := json.MarshalIndent(map[string]any{"build": sceneBuild(), "binary_sha256": fmt.Sprintf("%x", sha256.Sum256(binary)), "plan": p, "inputs": in.hashes, "png_sha256": hashes, "frames": times, "seconds": time.Since(start).Seconds(), "srgb": in.srgb, "raw": c.On("raw"), "movie": c.On("movie"), "hevc": c.On("hevc")}, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(out, "render.json"), receipt, 0644)
}
