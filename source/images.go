package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"image/color"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

const (
	// Images live in .focus/images, named after their content, so an image
	// pasted twice is kept once. Archived sessions keep pointing at them;
	// Wipe Archive deletes those that no session left shows, current or
	// archived, of either profile.
	imagesDirectory = "images"

	maxImageBytes = 20 * 1024 * 1024

	// A few hundred bytes can claim a huge picture; decoding one this size
	// takes about 200 MB, more would let a file run Focus out of memory.
	maxImagePixels = 50_000_000

	// llama.cpp's vision models take about one token for each 32 by 32
	// pixels: 2,066 for 1920×1080 and 906 for 1280×720 on Qwen. The count
	// before the server has seen an image is estimated from that.
	imagePixelsPerSide = 32

	// An image's share of the prompt, in the bytes the context estimate
	// counts in, as text takes about four bytes a token.
	bytesPerImageToken = 4
)

// ImagesConfig is the images key of the config file.
type ImagesConfig struct {
	// The longest side an image is sent with, in pixels: the page scales a
	// larger one down, as a full-HD screenshot costs about 2,000 tokens.
	// Zero sends images as they are.
	MaxSide int `json:"max_side"`
}

const (
	defaultImageMaxSide = 1280
	minImageMaxSide     = 256
	maxImageMaxSide     = 8192
)

func checkImageMaxSide(maxSide int) error {
	if maxSide != 0 && (maxSide < minImageMaxSide || maxSide > maxImageMaxSide) {
		return fmt.Errorf("the longest side must be 0, or between %d and %d pixels", minImageMaxSide, maxImageMaxSide)
	}

	return nil
}

// withDefaults keeps a value no page could save from being used.
func (imagesConfig ImagesConfig) withDefaults() ImagesConfig {
	if checkImageMaxSide(imagesConfig.MaxSide) != nil {
		imagesConfig.MaxSide = defaultImageMaxSide
	}

	return imagesConfig
}

// handleImagesConfig takes the image settings the page changed.
func (app *App) handleImagesConfig(response http.ResponseWriter, request *http.Request) {
	var imagesConfig ImagesConfig

	if err := json.NewDecoder(request.Body).Decode(&imagesConfig); err != nil {
		http.Error(response, `the body must be JSON like {"max_side": 1280}`, http.StatusBadRequest)
		return
	}

	if err := checkImageMaxSide(imagesConfig.MaxSide); err != nil {
		http.Error(response, err.Error(), http.StatusBadRequest)
		return
	}

	app.saveSetting(response, "images", imagesConfig, Event{Type: "images", ImagesConfig: &imagesConfig}, func() {
		app.config.Images = imagesConfig
		app.eachAgent(func(agent *Agent) { agent.SetImageMaxSide(imagesConfig.MaxSide) })
	})
}

// SetImageMaxSide sets how large focus__read sends an image. It takes no
// lock, so it may be called while a turn runs.
func (agent *Agent) SetImageMaxSide(maxSide int) {
	agent.imageMaxSide.Store(int32(maxSide))
}

// ImageRef is an image a message carries, as the session keeps it: the
// file's name in .focus/images and its size in pixels.
type ImageRef struct {
	Name   string `json:"name"`
	Width  int    `json:"width"`
	Height int    `json:"height"`
}

var imageNamePattern = regexp.MustCompile(`^[0-9a-f]{32}\.(png|jpg|gif)$`)

var imageExtensions = map[string]string{"image/png": ".png", "image/jpeg": ".jpg", "image/gif": ".gif"}

func imageFolder(directory string) string {
	return filepath.Join(directory, focusDirectoryName, imagesDirectory)
}

// imageTokens estimates what the model server counts for an image.
func imageTokens(ref ImageRef) int {
	return ceilDivide(ref.Width, imagePixelsPerSide) * ceilDivide(ref.Height, imagePixelsPerSide)
}

func ceilDivide(value, divisor int) int {
	return (value + divisor - 1) / divisor
}

func imageBytes(images []ImageRef) int {
	total := 0

	for _, ref := range images {
		total += imageTokens(ref) * bytesPerImageToken
	}

	return total
}

// describeImage is what a model that cannot see gets in an image's place.
func describeImage(ref ImageRef) string {
	return fmt.Sprintf("[image: %s, %d×%d]", ref.Name, ref.Width, ref.Height)
}

// saveImage keeps a PNG, JPEG or GIF in the project's image folder and
// returns how a message refers to it.
func saveImage(directory string, data []byte) (ImageRef, error) {
	if len(data) > maxImageBytes {
		return ImageRef{}, fmt.Errorf("the image is larger than %d MB", maxImageBytes/1024/1024)
	}

	extension, isKnown := imageExtensions[http.DetectContentType(data)]

	if !isKnown {
		return ImageRef{}, errors.New("only PNG, JPEG and GIF images can be sent")
	}

	config, _, err := image.DecodeConfig(bytes.NewReader(data))

	if err != nil {
		return ImageRef{}, fmt.Errorf("read the image: %w", err)
	}

	if config.Width*config.Height > maxImagePixels {
		return ImageRef{}, fmt.Errorf("the image is %d×%d, larger than Focus decodes", config.Width, config.Height)
	}

	// A file cut short keeps a valid header. Kept anyway, the model server
	// would fail on it in every later request of the session.
	if _, _, err := image.Decode(bytes.NewReader(data)); err != nil {
		return ImageRef{}, fmt.Errorf("read the image: %w", err)
	}

	digest := sha256.Sum256(data)
	ref := ImageRef{Name: hex.EncodeToString(digest[:16]) + extension, Width: config.Width, Height: config.Height}
	folder := imageFolder(directory)
	path := filepath.Join(folder, ref.Name)

	if err := focusLinkError(folder); err != nil {
		return ImageRef{}, err
	}

	if _, err := os.Stat(path); err == nil {
		return ref, nil
	}

	if err := os.MkdirAll(folder, 0o755); err != nil {
		return ImageRef{}, fmt.Errorf("create %s: %w", folder, err)
	}

	if err := writeImageFile(folder, path, data); err != nil {
		return ImageRef{}, fmt.Errorf("save the image: %w", err)
	}

	return ref, nil
}

// writeImageFile writes through a temporary file renamed into place, as an
// image under its final name is taken as complete: a write cut short by a
// full disk or a kill would otherwise be reused for every later copy.
func writeImageFile(folder, path string, data []byte) error {
	file, err := os.CreateTemp(folder, ".saving-*")

	if err != nil {
		return err
	}

	_, writeErr := file.Write(data)
	closeErr := file.Close()

	if err := errors.Join(writeErr, closeErr); err != nil {
		os.Remove(file.Name())
		return err
	}

	if err := os.Chmod(file.Name(), 0o644); err != nil {
		os.Remove(file.Name())
		return err
	}

	if err := os.Rename(file.Name(), path); err != nil {
		os.Remove(file.Name())
		return err
	}

	return nil
}

// decodeDataURL takes the bytes out of a data: URL, as the page sends a
// pasted image.
func decodeDataURL(dataURL string) ([]byte, error) {
	header, payload, isFound := strings.Cut(dataURL, ",")

	if !isFound || !strings.HasPrefix(header, "data:image/") || !strings.HasSuffix(header, ";base64") {
		return nil, errors.New("an image must be a base64 data: URL")
	}

	return base64.StdEncoding.DecodeString(payload)
}

// imageDataURL reads a kept image back as the model server takes it.
func imageDataURL(directory string, ref ImageRef) (string, error) {
	if !imageNamePattern.MatchString(ref.Name) {
		return "", fmt.Errorf("%q is not an image name", ref.Name)
	}

	path := filepath.Join(imageFolder(directory), ref.Name)

	if err := focusLinkError(path); err != nil {
		return "", err
	}

	data, err := os.ReadFile(path)

	if err != nil {
		return "", err
	}

	return "data:" + http.DetectContentType(data) + ";base64," + base64.StdEncoding.EncodeToString(data), nil
}

// readImageFile is focus__read on an image: a model that can see gets the
// image itself, scaled to the images setting, and one that cannot is told
// so. isImage is false for anything else, which focus__read reads as text.
func (agent *Agent) readImageFile(call ToolCall) (result string, images []ImageRef, isImage bool) {
	if call.Name != "focus__read" {
		return "", nil, false
	}

	requestedPath := callPath(call)
	path, err := resolveLookingPath(agent.directory, requestedPath)

	if err != nil {
		return "", nil, false
	}

	kind := sniffFile(path)

	switch {
	case kind == "image/webp":
		return fmt.Sprintf("Error: %s is a WebP image, which Focus cannot read. Convert it to PNG with focus__shell first, for example with dwebp.", requestedPath), nil, true
	case imageExtensions[kind] == "":
		return "", nil, false
	case !agent.canSee:
		return fmt.Sprintf("Error: %s is an image, and this model cannot see images. Describe what you need from it to the user instead.", requestedPath), nil, true
	}

	ref, originalWidth, originalHeight, err := keepImageFile(agent.directory, path, int(agent.imageMaxSide.Load()))

	if err != nil {
		return fmt.Sprintf("Error: %s could not be read as an image: %v.", requestedPath, err), nil, true
	}

	result = fmt.Sprintf("%s: an image, %d×%d.", requestedPath, ref.Width, ref.Height)

	if ref.Width != originalWidth || ref.Height != originalHeight {
		result = fmt.Sprintf("%s: an image, scaled down from %d×%d to %d×%d.", requestedPath, originalWidth, originalHeight, ref.Width, ref.Height)
	}

	return result, []ImageRef{ref}, true
}

// sniffFile says what kind of file this is from its first bytes, or ""
// when it cannot be read. Only a regular file is opened, as opening a named
// pipe waits for a writer.
func sniffFile(path string) string {
	if info, err := os.Stat(path); err != nil || !info.Mode().IsRegular() {
		return ""
	}

	file, err := os.Open(path)

	if err != nil {
		return ""
	}

	defer file.Close()

	head := make([]byte, 512)
	count, _ := file.Read(head)

	return http.DetectContentType(head[:count])
}

// keepImageFile keeps a copy of an image file in the project's image folder,
// scaled down first when its longest side is over maxSide. saveImage checks
// that the whole image decodes.
func keepImageFile(directory, path string, maxSide int) (ref ImageRef, originalWidth, originalHeight int, err error) {
	info, err := os.Stat(path)

	if err != nil {
		return ImageRef{}, 0, 0, err
	}

	if info.Size() > maxImageBytes {
		return ImageRef{}, 0, 0, fmt.Errorf("it is larger than %d MB", maxImageBytes/1024/1024)
	}

	data, err := os.ReadFile(path)

	if err != nil {
		return ImageRef{}, 0, 0, err
	}

	config, _, err := image.DecodeConfig(bytes.NewReader(data))

	if err != nil {
		return ImageRef{}, 0, 0, err
	}

	if config.Width*config.Height > maxImagePixels {
		return ImageRef{}, 0, 0, fmt.Errorf("it is %d×%d, larger than Focus decodes", config.Width, config.Height)
	}

	if maxSide > 0 && max(config.Width, config.Height) > maxSide {
		decoded, _, err := image.Decode(bytes.NewReader(data))

		if err != nil {
			return ImageRef{}, 0, 0, err
		}

		var buffer bytes.Buffer

		if err := png.Encode(&buffer, scaleDown(decoded, maxSide)); err != nil {
			return ImageRef{}, 0, 0, err
		}

		data = buffer.Bytes()
	}

	ref, err = saveImage(directory, data)

	return ref, config.Width, config.Height, err
}

// scaleDown shrinks an image so its longest side is maxSide, each new pixel
// the average of the ones it covers, which keeps text and thin lines
// readable where taking every nth pixel would drop them.
func scaleDown(source image.Image, maxSide int) image.Image {
	bounds := source.Bounds()
	scale := float64(maxSide) / float64(max(bounds.Dx(), bounds.Dy()))
	width := max(1, int(float64(bounds.Dx())*scale+0.5))
	height := max(1, int(float64(bounds.Dy())*scale+0.5))
	scaled := image.NewRGBA(image.Rect(0, 0, width, height))

	for y := range height {
		top := bounds.Min.Y + y*bounds.Dy()/height
		bottom := max(top+1, bounds.Min.Y+(y+1)*bounds.Dy()/height)

		for x := range width {
			left := bounds.Min.X + x*bounds.Dx()/width
			right := max(left+1, bounds.Min.X+(x+1)*bounds.Dx()/width)

			var red, green, blue, alpha, count uint64

			for sourceY := top; sourceY < bottom; sourceY++ {
				for sourceX := left; sourceX < right; sourceX++ {
					pixelRed, pixelGreen, pixelBlue, pixelAlpha := source.At(sourceX, sourceY).RGBA()
					red, green, blue, alpha = red+uint64(pixelRed), green+uint64(pixelGreen), blue+uint64(pixelBlue), alpha+uint64(pixelAlpha)
					count++
				}
			}

			scaled.SetRGBA(x, y, color.RGBA{R: uint8(red / count >> 8), G: uint8(green / count >> 8), B: uint8(blue / count >> 8), A: uint8(alpha / count >> 8)})
		}
	}

	return scaled
}

// handleImage serves a kept image, for the thumbnails in the transcript.
func (app *App) handleImage(response http.ResponseWriter, request *http.Request) {
	name := request.PathValue("name")

	if !imageNamePattern.MatchString(name) {
		http.NotFound(response, request)
		return
	}

	path := filepath.Join(imageFolder(app.directory), name)

	if focusLinkError(path) != nil {
		http.NotFound(response, request)
		return
	}

	response.Header().Set("Cache-Control", "private, max-age=86400, immutable")
	http.ServeFile(response, request, path)
}
