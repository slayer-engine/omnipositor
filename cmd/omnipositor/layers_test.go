package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/slayer-engine/omnipositor/compare"
	"github.com/slayer-engine/scrith/render/frame"
	"github.com/slayer-engine/slayer/raw"
)

// TestLayers compares an ordinary whole draw with cropped foreground passes.
//
//	tests: declareLayers, readLayers, layerLight, layerInput.layerImage, layerInput.layerBlend, layersCommand, tool
//	behaviour: split foreground on a constant plate reproduces the whole linear render
//	added: 2026-12-29
func TestLayers(t *testing.T) {
	dir := t.TempDir()
	plate := frame.New(1, 1)
	plate.Pix[0] = frame.Pixel{R: .1, G: .1, B: .1}
	if err := raw.Write(filepath.Join(dir, "land-0000.pfm"), plate); err != nil {
		t.Fatal(err)
	}
	root, err := filepath.Abs("testdata/layers")
	if err != nil {
		t.Fatal(err)
	}
	plan := fmt.Sprintf(`version: 1
width: 32
height: 24
fps: 24
from: 0
to: 1
print: {exposure: 2.3, knee: 0.75, top: 8}
light-table: table.tsv
layers:
 - {name: land, frames: land-%%04d.pfm, scale-fit: cover}
 - name: driver
   frames: %[1]s/sun-%%04d.pfm
   sky-frames: %[1]s/sky-%%04d.pfm
   matte-frames: %[1]s/matte-%%04d.png
   region: [9,6,14,12]
`, root)
	for name, s := range map[string]string{"plan.yaml": plan, "table.tsv": "seconds\tsun\tred\tgreen\tblue\n0\t1\t1\t1\t1\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s), 0644); err != nil {
			t.Fatal(err)
		}
	}
	out := filepath.Join(dir, "result")
	args := []string{"layers", filepath.Join(dir, "plan.yaml"), "--out", out, "--raw"}
	var log bytes.Buffer
	if tool().Run(append(args, "--dry-run"), &log, &log) != 0 {
		t.Fatal(log.String())
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Fatal("dry run wrote output")
	}
	if tool().Run(args, &log, &log) != 0 {
		t.Fatal(log.String())
	}
	if tool().Run(args, io.Discard, io.Discard) == 0 {
		t.Fatal("reused directory")
	}
	r, err := compare.CompareRaw(filepath.Join(root, "whole.pfm"), filepath.Join(out, "frame-000000.pfm"))
	if err != nil {
		t.Fatal(err)
	}
	t.Log("max absolute error", r.MaxDifference)
	for _, v := range r.MaxDifference {
		if v > 1e-5 {
			t.Fatal(r.MaxDifference, r.MaxAt)
		}
	}
	for _, file := range []string{"render.json", "frame-000000.png"} {
		if _, err := os.Stat(filepath.Join(out, file)); err != nil {
			t.Fatal(err)
		}
	}
	receiptBytes, err := os.ReadFile(filepath.Join(out, "render.json"))
	if err != nil {
		t.Fatal(err)
	}
	var receipt struct {
		Inputs map[string]string `json:"inputs"`
	}
	if err := json.Unmarshal(receiptBytes, &receipt); err != nil {
		t.Fatal(err)
	}
	landBytes, err := os.ReadFile(filepath.Join(dir, "land-0000.pfm"))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := receipt.Inputs["land-0000.pfm"], fmt.Sprintf("%x", sha256.Sum256(landBytes)); got != want {
		t.Fatalf("land hash = %s, want %s", got, want)
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	movieOut := filepath.Join(dir, "movie-dry")
	if tool().Run([]string{"layers", filepath.Join(dir, "plan.yaml"), "--out", movieOut, "--movie", "--ffmpeg", exe, "--dry-run"}, &log, &log) != 0 {
		t.Fatal(log.String())
	}
	if _, err := os.Stat(movieOut); !os.IsNotExist(err) {
		t.Fatal("movie dry run created output")
	}
	p := layerPlan{From: 1, To: 2, FPS: 2, Table: "t"}
	light, err := layerLight(p, []byte("0\t0\t1\t0\t0\n1\t1\t0\t1\t1"))
	if err != nil || light[0] != [4]float32{.5, .5, .5, .5} {
		t.Fatal(light, err)
	}
	in := layerInput{dir: dir, cache: map[string]*frame.Frame{}, hashes: map[string]string{}}
	dst := frame.New(1, 1)
	if err := in.layerBlend(dst, layerSpec{Sun: "land-0000.pfm", Sky: "land-0000.pfm"}, 0, light[0]); err != nil {
		t.Fatal(err)
	}
	// The same mask must attenuate the plate once in either convention.
	mask, err := in.layerImage(filepath.Join(root, "matte-0000.png"), -1, true)
	if err != nil {
		t.Fatal(err)
	}
	var edge int
	for j, p := range mask.Pix {
		if p.Cover > 0 && p.Cover < 1 {
			edge = j
			break
		}
	}
	a := mask.Pix[edge].Cover
	if a <= 0 || a >= 1 {
		t.Fatal("missing edge")
	}
	for _, premul := range []bool{true, false} {
		src := frame.New(mask.W, mask.H)
		src.Pix[edge].R = 2
		if premul {
			src.Pix[edge].R *= a
		}
		in.cache["false:bright"] = src
		in.cache["false:dark"] = frame.New(mask.W, mask.H)
		target := frame.New(mask.W, mask.H)
		target.Pix[edge].R = 1
		err := in.layerBlend(target, layerSpec{Sun: "bright", Sky: "dark", Matte: filepath.Join(root, "matte-0000.png"), Premultiplied: premul}, 0, [4]float32{1})
		if err != nil || target.Pix[edge].R != 2*a+(1-a) {
			t.Fatal(premul, target.Pix[edge], err)
		}
	}
	in.srgb = true
	rgb, err := in.layerImage(filepath.Join(root, "matte-0000.png"), -1, false)
	if err != nil || rgb.Pix[edge].R >= a {
		t.Fatal("missing inverse transfer", err)
	}
	weight := float32(.5)
	if err := in.layerBlend(dst, layerSpec{Add: "land-0000.pfm", Weight: &weight}, 0, light[0]); err != nil || dst.Pix[0].R != .15 {
		t.Fatal(dst, err)
	}
}

// TestLayersRefused
//
//	tests: readLayers, layerLight, layerInput.layerImage, layerInput.layerBlend, layersCommand
//	behaviour: unsafe sources, regions and missing light samples fail closed
//	added: 2026-12-29
//	anti-test of: TestLayers
func TestLayersRefused(t *testing.T) {
	for _, s := range []string{"0 1 1 1 1", "0 1 1 1 1\n0 1 1 1 1", "0 2 1 1 1", "0 1 NaN 1 1", "1 1 1 1 1\n0 1 1 1 1"} {
		if _, err := layerLight(layerPlan{To: 2, FPS: 1, Table: "t"}, []byte(strings.ReplaceAll(s, " ", "\t"))); err == nil {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"region: [1,0,2,2]", "region: [-1,0,1,1]", "region: [0,0]", "sun: a.pfm", "typo: true", "weight: 1"} {
		if _, err := readLayers([]byte("{version: 1, width: 2, height: 2, from: 0, to: 1, fps: 1, layers: [{name: a, frames: a-%d.pfm, " + s + "}]}")); err == nil {
			t.Fatal(s)
		}
	}
	in := layerInput{dir: "testdata/layers", cache: map[string]*frame.Frame{}, hashes: map[string]string{}}
	for _, s := range []string{"matte-%04d.png", "sky-%04d.pfm"} {
		if err := in.layerBlend(frame.New(1, 1), layerSpec{Frames: s}, 0, [4]float32{}); err == nil {
			t.Fatal(s)
		}
	}
	if tool().Run([]string{"layers"}, io.Discard, io.Discard) == 0 {
		t.Fatal("missing plan")
	}
	// Excess layer count is refused.
	var many strings.Builder
	many.WriteString("{version: 1, width: 2, height: 2, from: 0, to: 1, fps: 1, layers: [")
	for i := range maxLayerCount + 1 {
		if i > 0 {
			many.WriteByte(',')
		}
		fmt.Fprintf(&many, "{name: l%d, frames: a-%%d.pfm}", i)
	}
	many.WriteString("]}")
	if _, err := readLayers([]byte(many.String())); err == nil {
		t.Fatal("accepted too many layers")
	}
	dir := t.TempDir()
	plate := frame.New(2, 2)
	if err := raw.Write(filepath.Join(dir, "a-0.pfm"), plate); err != nil {
		t.Fatal(err)
	}
	validPlan := filepath.Join(dir, "plan.yaml")
	if err := os.WriteFile(validPlan, []byte("version: 1\nwidth: 2\nheight: 2\nfps: 24\nfrom: 0\nto: 1\nlayers:\n  - {name: a, frames: a-%d.pfm}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	// Movie output requires an explicit absolute executable --ffmpeg before creating output.
	for i, extra := range [][]string{
		{"--movie"},
		{"--movie", "--ffmpeg", "ffmpeg"},
		{"--movie", "--ffmpeg", "./bin/ffmpeg"},
		{"--movie", "--ffmpeg", filepath.Join(dir, "missing-ffmpeg")},
	} {
		out := filepath.Join(dir, fmt.Sprintf("movie-bad-%d", i))
		args := append([]string{"layers", validPlan, "--out", out}, extra...)
		if tool().Run(args, io.Discard, io.Discard) == 0 {
			t.Fatalf("accepted bad movie flags %v", extra)
		}
		if _, err := os.Lstat(out); !os.IsNotExist(err) {
			t.Fatalf("created output %s on bad movie flags %v", out, extra)
		}
	}
	// Non-regular plan and light-table paths (FIFOs) fail immediately without blocking.
	planFIFO := filepath.Join(dir, "plan.fifo")
	if err := syscall.Mkfifo(planFIFO, 0600); err != nil {
		t.Fatal(err)
	}
	if tool().Run([]string{"layers", planFIFO, "--out", filepath.Join(dir, "fifo-plan-out")}, io.Discard, io.Discard) == 0 {
		t.Fatal("accepted FIFO plan")
	}
	tableFIFO := filepath.Join(dir, "table.fifo")
	if err := syscall.Mkfifo(tableFIFO, 0600); err != nil {
		t.Fatal(err)
	}
	tablePlan := filepath.Join(dir, "table-plan.yaml")
	if err := os.WriteFile(tablePlan, []byte("version: 1\nwidth: 2\nheight: 2\nfps: 24\nfrom: 0\nto: 1\nlight-table: table.fifo\nlayers:\n  - {name: a, frames: a-%d.pfm}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if tool().Run([]string{"layers", tablePlan, "--out", filepath.Join(dir, "fifo-table-out")}, io.Discard, io.Discard) == 0 {
		t.Fatal("accepted FIFO light-table")
	}
	// Oversized plan is refused by readInput before parsing.
	hugePlan := filepath.Join(dir, "huge.yaml")
	if err := os.WriteFile(hugePlan, bytes.Repeat([]byte("#"), maxLayerPlanBytes+1), 0644); err != nil {
		t.Fatal(err)
	}
	if tool().Run([]string{"layers", hugePlan, "--out", filepath.Join(dir, "huge-out")}, io.Discard, io.Discard) == 0 {
		t.Fatal("accepted oversized plan")
	}
}
