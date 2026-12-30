package compare

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"io"
	"math"
	"os"
	"syscall"

	"github.com/slayer-engine/scrith/render/frame"
)

const (
	pixelLimit        = 4096 * 4096
	maxPNGHeaderBytes = 1 << 20
)

type boundedPrefix struct {
	limit int
	data  []byte
}

// Write appends p up to limit bytes and returns an error if exceeded.
func (b *boundedPrefix) Write(p []byte) (int, error) {
	if len(p) > b.limit-len(b.data) {
		return 0, fmt.Errorf("PNG header exceeds %d bytes", b.limit)
	}
	b.data = append(b.data, p...)
	return len(p), nil
}

type Result struct {
	Width             int
	Height            int
	Pixels            int
	MaxDifference     [3]uint8
	FractionWithinOne float64
	PSNR              float64
	Histogram         [256]uint64
	Difference        *image.RGBA
}

type RawResult struct {
	Width             int
	Height            int
	Pixels            int
	MaxDifference     [3]float64
	MaxAt             [3]image.Point
	FractionWithinOne float64
	PSNR              float64
	Histogram         [256]uint64
	Difference        *image.RGBA
}

// CompareImages compares two images of the same size, red, green and blue
// only, as 8-bit values. It refuses nil images, differing sizes and more than
// 16777216 pixels. The result has the largest difference per channel, the
// fraction of pixels within one code value in every channel, PSNR against a
// peak of 255, a histogram of the differences, and a difference image scaled
// so the largest difference is 255.
func CompareImages(oracle, candidate image.Image) (Result, error) {
	if oracle == nil || candidate == nil {
		return Result{}, errors.New("compare: nil image")
	}
	bounds := oracle.Bounds()
	other := candidate.Bounds()
	width, height := bounds.Dx(), bounds.Dy()
	if width < 1 || height < 1 || width != other.Dx() || height != other.Dy() {
		return Result{}, fmt.Errorf("compare: image sizes differ: %dx%d and %dx%d", width, height, other.Dx(), other.Dy())
	}
	if height > pixelLimit || width > pixelLimit/height {
		return Result{}, errors.New("compare: image exceeds the image ceiling")
	}

	result := Result{Width: width, Height: height, Pixels: width * height, Difference: image.NewRGBA(image.Rect(0, 0, width, height))}
	var squared float64
	within := 0
	maxAbs := uint8(0)
	for y := 0; y < height; y++ {
		for x := 0; x < width; x++ {
			a := color.NRGBAModel.Convert(oracle.At(bounds.Min.X+x, bounds.Min.Y+y)).(color.NRGBA)
			b := color.NRGBAModel.Convert(candidate.At(other.Min.X+x, other.Min.Y+y)).(color.NRGBA)
			av := [3]uint8{a.R, a.G, a.B}
			bv := [3]uint8{b.R, b.G, b.B}
			pixelWithin := true
			var diff [3]uint8
			for channel := range av {
				d := int(av[channel]) - int(bv[channel])
				if d < 0 {
					d = -d
				}
				diff[channel] = uint8(d)
				result.Histogram[d]++
				squared += float64(d * d)
				if diff[channel] > result.MaxDifference[channel] {
					result.MaxDifference[channel] = diff[channel]
				}
				if diff[channel] > 1 {
					pixelWithin = false
				}
				if diff[channel] > maxAbs {
					maxAbs = diff[channel]
				}
			}
			if pixelWithin {
				within++
			}
			result.Difference.SetRGBA(x, y, color.RGBA{R: diff[0], G: diff[1], B: diff[2], A: 255})
		}
	}
	result.FractionWithinOne = float64(within) / float64(result.Pixels)
	result.PSNR = psnr(255, squared, float64(result.Pixels*3))
	if maxAbs > 0 {
		for i, pixel := range result.Difference.Pix {
			if i%4 == 3 {
				continue
			}
			result.Difference.Pix[i] = uint8(uint16(pixel) * 255 / uint16(maxAbs))
		}
	}
	return result, nil
}

// ComparePNG reads two PNG files and compares them with CompareImages. If
// differencePath is not empty it writes the difference image there as a new
// file, refusing one that exists and removing it if writing fails.
func ComparePNG(oraclePath, candidatePath, differencePath string) (Result, error) {
	oracle, _, err := ReadPNG(oraclePath)
	if err != nil {
		return Result{}, err
	}
	candidate, _, err := ReadPNG(candidatePath)
	if err != nil {
		return Result{}, err
	}
	result, err := CompareImages(oracle, candidate)
	if err != nil {
		return Result{}, err
	}
	if differencePath != "" {
		file, err := os.OpenFile(differencePath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
		if err != nil {
			return Result{}, fmt.Errorf("compare: create difference image: %w", err)
		}
		if err := png.Encode(file, result.Difference); err != nil {
			closeErr := file.Close()
			removeErr := os.Remove(differencePath)
			return Result{}, fmt.Errorf("compare: encode difference image: %w", errors.Join(err, closeErr, removeErr))
		}
		if err := file.Close(); err != nil {
			removeErr := os.Remove(differencePath)
			return Result{}, fmt.Errorf("compare: close difference image: %w", errors.Join(err, removeErr))
		}
	}
	return result, nil
}

// CompareRaw compares two colour PFM files of the same size, in float values,
// and refuses samples that are not finite. MaxAt gives the pixel of each
// channel's largest difference. PSNR takes the largest absolute sample as the
// peak, within one means within a 255th of it, and the histogram and the
// difference image are scaled to the largest difference.
func CompareRaw(oraclePath, candidatePath string) (RawResult, error) {
	oracle, _, err := ReadRawFile(oraclePath)
	if err != nil {
		return RawResult{}, err
	}
	candidate, _, err := ReadRawFile(candidatePath)
	if err != nil {
		return RawResult{}, err
	}
	if oracle.W != candidate.W || oracle.H != candidate.H {
		return RawResult{}, fmt.Errorf("compare: raw sizes differ: %dx%d and %dx%d", oracle.W, oracle.H, candidate.W, candidate.H)
	}
	result := RawResult{Width: oracle.W, Height: oracle.H, Pixels: oracle.W * oracle.H}
	result.Difference = image.NewRGBA(image.Rect(0, 0, oracle.W, oracle.H))
	var squared, peak float64
	for i := range oracle.Pix {
		a := [3]float64{float64(oracle.Pix[i].R), float64(oracle.Pix[i].G), float64(oracle.Pix[i].B)}
		b := [3]float64{float64(candidate.Pix[i].R), float64(candidate.Pix[i].G), float64(candidate.Pix[i].B)}
		for channel := range a {
			if math.IsNaN(a[channel]) || math.IsInf(a[channel], 0) || math.IsNaN(b[channel]) || math.IsInf(b[channel], 0) {
				return RawResult{}, fmt.Errorf("compare: non-finite raw sample at pixel %d channel %d", i, channel)
			}
			if math.Abs(a[channel]) > peak {
				peak = math.Abs(a[channel])
			}
			if math.Abs(b[channel]) > peak {
				peak = math.Abs(b[channel])
			}
			difference := math.Abs(a[channel] - b[channel])
			if difference > result.MaxDifference[channel] {
				result.MaxDifference[channel] = difference
				result.MaxAt[channel] = image.Pt(i%oracle.W, i/oracle.W)
			}
			squared += difference * difference
		}
	}
	result.PSNR = psnr(peak, squared, float64(result.Pixels*3))
	maximum := math.Max(result.MaxDifference[0], math.Max(result.MaxDifference[1], result.MaxDifference[2]))
	within := 0
	for index := range oracle.Pix {
		first := [3]float64{float64(oracle.Pix[index].R), float64(oracle.Pix[index].G), float64(oracle.Pix[index].B)}
		second := [3]float64{float64(candidate.Pix[index].R), float64(candidate.Pix[index].G), float64(candidate.Pix[index].B)}
		var scaled [3]uint8
		pixelWithin := true
		for channel := range first {
			difference := math.Abs(first[channel] - second[channel])
			if maximum > 0 {
				scaled[channel] = uint8(math.Round(255 * difference / maximum))
			}
			result.Histogram[scaled[channel]]++
			if difference > peak/255 {
				pixelWithin = false
			}
		}
		if pixelWithin {
			within++
		}
		result.Difference.SetRGBA(index%oracle.W, index/oracle.W, color.RGBA{R: scaled[0], G: scaled[1], B: scaled[2], A: 255})
	}
	result.FractionWithinOne = float64(within) / float64(result.Pixels)
	return result, nil
}

// ReadRawFile reads a colour PFM file into a frame and returns the SHA-256 of
// the decoded bytes in a single pass. It needs the PF marker, a size and a
// scale; a negative scale means little-endian samples, and each sample is
// multiplied by the size of the scale. Rows are stored bottom first. It refuses
// files that are not regular, too big, short of pixels or modified during read.
func ReadRawFile(path string) (*frame.Frame, [32]byte, error) {
	var zero [32]byte
	file, err := openRegular(path)
	if err != nil {
		return nil, zero, fmt.Errorf("compare: open raw %q: %w", path, err)
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return nil, zero, fmt.Errorf("compare: inspect raw %q: %w", path, err)
	}
	hash := sha256.New()
	reader := bufio.NewReader(io.TeeReader(file, hash))
	var lines [3]string
	var headerBytes int64
	for i := range lines {
		line, err := reader.ReadSlice('\n')
		if err != nil {
			return nil, zero, fmt.Errorf("compare: raw %q has an invalid or oversized header: %w", path, err)
		}
		headerBytes += int64(len(line))
		lines[i] = string(line)
	}
	var marker string
	if _, err := fmt.Sscanln(lines[0], &marker); err != nil || marker != "PF" {
		return nil, zero, fmt.Errorf("compare: raw %q is not a colour PFM", path)
	}
	var width, height int
	if _, err := fmt.Sscanln(lines[1], &width, &height); err != nil || width < 1 || height < 1 {
		return nil, zero, fmt.Errorf("compare: raw %q has invalid dimensions", path)
	}
	var scale float64
	if _, err := fmt.Sscanln(lines[2], &scale); err != nil || scale == 0 || math.IsNaN(scale) || math.IsInf(scale, 0) {
		return nil, zero, fmt.Errorf("compare: raw %q has invalid scale", path)
	}
	factor := math.Abs(scale)
	if height > pixelLimit || width > pixelLimit/height {
		return nil, zero, fmt.Errorf("compare: raw %q exceeds the image ceiling", path)
	}
	pixelBytes := int64(width) * int64(height) * 12
	if !before.Mode().IsRegular() || before.Size()-headerBytes < pixelBytes {
		return nil, zero, fmt.Errorf("compare: raw %q ends before its pixels do", path)
	}
	var order binary.ByteOrder = binary.BigEndian
	if scale < 0 {
		order = binary.LittleEndian
	}
	result := frame.New(width, height)
	row := make([]byte, width*12)
	for y := height - 1; y >= 0; y-- {
		if _, err := io.ReadFull(reader, row); err != nil {
			return nil, zero, fmt.Errorf("compare: raw %q ends before its pixels do: %w", path, err)
		}
		for x := 0; x < width; x++ {
			index := x * 12
			red := math.Float32frombits(order.Uint32(row[index:]))
			green := math.Float32frombits(order.Uint32(row[index+4:]))
			blue := math.Float32frombits(order.Uint32(row[index+8:]))
			pixel := frame.Pixel{
				R: float32(float64(red) * factor),
				G: float32(float64(green) * factor),
				B: float32(float64(blue) * factor),
			}
			result.Set(x, y, pixel)
		}
	}
	extraLimit := max(int64(0), before.Size()-headerBytes-pixelBytes)
	extra, err := io.Copy(io.Discard, io.LimitReader(reader, extraLimit+1))
	if err != nil {
		return nil, zero, fmt.Errorf("compare: read raw %q: %w", path, err)
	}
	after, err := file.Stat()
	if err != nil {
		return nil, zero, fmt.Errorf("compare: inspect raw %q: %w", path, err)
	}
	if extra > extraLimit || after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return nil, zero, fmt.Errorf("compare: raw %q changed while reading", path)
	}
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	return result, digest, nil
}

// ReadPNG decodes the PNG file at path, which must be regular, and returns the
// SHA-256 of the decoded byte stream in a single pass. It captures at most
// maxPNGHeaderBytes while checking the header so Decode consumes the exact
// validated bytes without seeking or unbounded buffering.
func ReadPNG(path string) (image.Image, [32]byte, error) {
	var zero [32]byte
	file, err := openRegular(path)
	if err != nil {
		return nil, zero, fmt.Errorf("compare: open PNG %q: %w", path, err)
	}
	defer file.Close()
	before, err := file.Stat()
	if err != nil {
		return nil, zero, fmt.Errorf("compare: inspect PNG %q: %w", path, err)
	}
	prefix := boundedPrefix{limit: maxPNGHeaderBytes}
	config, err := png.DecodeConfig(io.TeeReader(file, &prefix))
	if err != nil {
		return nil, zero, fmt.Errorf("compare: decode PNG %q: %w", path, err)
	}
	if config.Width < 1 || config.Height < 1 || config.Height > pixelLimit || config.Width > pixelLimit/config.Height {
		return nil, zero, fmt.Errorf("compare: PNG %q exceeds the image ceiling", path)
	}
	hash := sha256.New()
	stream := io.TeeReader(io.MultiReader(bytes.NewReader(prefix.data), file), hash)
	img, err := png.Decode(stream)
	if err != nil {
		return nil, zero, fmt.Errorf("compare: decode PNG %q: %w", path, err)
	}
	if _, err := io.Copy(io.Discard, io.LimitReader(stream, before.Size()+1)); err != nil {
		return nil, zero, fmt.Errorf("compare: read PNG %q: %w", path, err)
	}
	after, err := file.Stat()
	if err != nil {
		return nil, zero, fmt.Errorf("compare: inspect PNG %q: %w", path, err)
	}
	if after.Size() != before.Size() || !after.ModTime().Equal(before.ModTime()) {
		return nil, zero, fmt.Errorf("compare: PNG %q changed while reading", path)
	}
	var digest [32]byte
	copy(digest[:], hash.Sum(nil))
	return img, digest, nil
}

// openRegular opens path for reading without blocking, so a pipe cannot stall
// it, and returns it if it is a regular file. Otherwise it closes it and fails.
func openRegular(path string) (*os.File, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil {
		file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		file.Close()
		return nil, errors.New("not a regular file")
	}
	return file, nil
}

// psnr is the peak signal to noise ratio in dB for squared, the sum of squared
// differences over samples samples, against peak. It is positive infinity when
// there is no difference, and negative infinity when peak is zero.
func psnr(peak, squared, samples float64) float64 {
	if squared == 0 {
		return math.Inf(1)
	}
	if peak == 0 {
		return math.Inf(-1)
	}
	return 10 * math.Log10(peak*peak/(squared/samples))
}
