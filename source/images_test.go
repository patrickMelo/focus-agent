package main

import (
	"bytes"
	"encoding/base64"
	"encoding/binary"
	"encoding/json"
	"hash/crc32"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func testPNG(test *testing.T, width, height int) []byte {
	var buffer bytes.Buffer

	if err := png.Encode(&buffer, image.NewRGBA(image.Rect(0, 0, width, height))); err != nil {
		test.Fatal(err)
	}

	return buffer.Bytes()
}

// An image is kept once under a name from its content, with its size; what
// is not an image is refused.
func TestSaveImage(test *testing.T) {
	directory := test.TempDir()
	data := testPNG(test, 64, 32)

	ref, err := saveImage(directory, data)

	if err != nil || !imageNamePattern.MatchString(ref.Name) || ref.Width != 64 || ref.Height != 32 {
		test.Fatalf("%+v, %v", ref, err)
	}

	if again, err := saveImage(directory, data); err != nil || again != ref {
		test.Errorf("saved again as %+v, %v", again, err)
	}

	if entries, _ := os.ReadDir(imageFolder(directory)); len(entries) != 1 {
		test.Errorf("%d files kept", len(entries))
	}

	if _, err := saveImage(directory, []byte("not an image")); err == nil {
		test.Error("text was kept as an image")
	}

	dataURL := "data:image/png;base64," + base64.StdEncoding.EncodeToString(data)

	if decoded, err := decodeDataURL(dataURL); err != nil || !bytes.Equal(decoded, data) {
		test.Errorf("data URL decoded with %v", err)
	}

	if _, err := decodeDataURL("https://example.org/a.png"); err == nil {
		test.Error("a web address was taken as a data URL")
	}
}

// A model that sees gets the images as parts after the text; one that does
// not, or an image that is gone, gets a line naming it.
func TestWireMessagesImages(test *testing.T) {
	ref := ImageRef{Name: "0123456789abcdef0123456789abcdef.png", Width: 1280, Height: 720}
	messages := []Message{{Role: "user", Content: "plain"}, {Role: "user", Content: "look", Images: []ImageRef{ref}}}

	seeing, _ := json.Marshal(wireMessages(messages, func(ImageRef) (string, error) { return "data:image/png;base64,AAAA", nil }))
	blind, _ := json.Marshal(wireMessages(messages, nil))
	missingFolder := test.TempDir()
	gone, _ := json.Marshal(wireMessages(messages, func(ref ImageRef) (string, error) { return imageDataURL(missingFolder, ref) }))

	if !strings.Contains(string(seeing), `"content":[{"text":"look","type":"text"},{"image_url":{"url":"data:image/png;base64,AAAA"},"type":"image_url"}]`) || strings.Contains(string(seeing), `"images"`) {
		test.Errorf("seeing: %s", seeing)
	}

	if !strings.Contains(string(blind), `"content":"look\n[image: 0123456789abcdef0123456789abcdef.png, 1280×720]"`) {
		test.Errorf("blind: %s", blind)
	}

	if !bytes.Equal(gone, blind) {
		test.Errorf("a gone image: %s", gone)
	}

	if imageTokens(ref) != 920 {
		test.Errorf("estimated %d tokens for 1280×720", imageTokens(ref))
	}
}

// The setting has a default, keeps a saved value and drops one no page
// could save.
func TestImagesConfig(test *testing.T) {
	directory := test.TempDir()

	if config, _ := loadConfig(directory); config.Images.MaxSide != defaultImageMaxSide {
		test.Errorf("default %d", config.Images.MaxSide)
	}

	saveConfigKey(directory, "images", ImagesConfig{MaxSide: 0})

	if config, _ := loadConfig(directory); config.Images.withDefaults().MaxSide != 0 {
		test.Errorf("saved 0, loaded %d", config.Images.MaxSide)
	}

	if checkImageMaxSide(100) == nil || checkImageMaxSide(9000) == nil || checkImageMaxSide(2048) != nil {
		test.Error("wrong limits")
	}

	if (ImagesConfig{MaxSide: 50}).withDefaults().MaxSide != defaultImageMaxSide {
		test.Error("an invalid value was kept")
	}
}

// A replayed user message shows its images, and Wipe Archive deletes only
// those no session shows.
func TestImagesInSession(test *testing.T) {
	directory := test.TempDir()
	session, _, err := OpenSession(directory)

	if err != nil {
		test.Fatal(err)
	}

	ref, err := saveImage(directory, testPNG(test, 8, 8))

	if err != nil {
		test.Fatal(err)
	}

	shown := Record{Message: Message{Role: "user", Content: "see", Images: []ImageRef{ref}}}

	if err := session.Append(shown); err != nil {
		test.Fatal(err)
	}

	events := eventsFromRecords([]Record{shown})

	if len(events) == 0 || len(events[0].Images) != 1 || events[0].Images[0] != ref {
		test.Errorf("events %+v", events)
	}

	unshownRef, err := saveImage(directory, testPNG(test, 9, 9))

	if err != nil {
		test.Fatal(err)
	}

	if _, err := session.WipeArchive(); err != nil {
		test.Fatal(err)
	}

	if _, err := os.Stat(filepath.Join(imageFolder(directory), ref.Name)); err != nil {
		test.Errorf("the current session's image is gone: %v", err)
	}

	if _, err := os.Stat(filepath.Join(imageFolder(directory), unshownRef.Name)); !os.IsNotExist(err) {
		test.Errorf("an image no session shows is still there: %v", err)
	}
}

// focus__read gives a model that sees the image, scaled to the setting; one
// that does not is told so, and a text file is left to focus__read.
func TestReadImageFile(test *testing.T) {
	directory := test.TempDir()
	os.WriteFile(filepath.Join(directory, "wide.png"), testPNG(test, 3000, 1500), 0o644)
	os.WriteFile(filepath.Join(directory, "notes.txt"), []byte("hello"), 0o644)

	agent := NewAgent(&Client{}, directory, "prompt", nil, nil, func(Event) {})
	agent.SetImageMaxSide(1280)
	call := ToolCall{Name: "focus__read", Arguments: `{"path":"wide.png"}`}

	if result, _, isImage := agent.readImageFile(call); !isImage || !strings.Contains(result, "cannot see images") {
		test.Errorf("blind model got %q", result)
	}

	agent.canSee = true
	result, images, isImage := agent.readImageFile(call)

	if !isImage || len(images) != 1 || images[0].Width != 1280 || images[0].Height != 640 || !strings.Contains(result, "scaled down from 3000×1500 to 1280×640") {
		test.Fatalf("%q, %+v", result, images)
	}

	if _, err := os.Stat(filepath.Join(imageFolder(directory), images[0].Name)); err != nil {
		test.Errorf("scaled image not kept: %v", err)
	}

	if _, _, isImage := agent.readImageFile(ToolCall{Name: "focus__read", Arguments: `{"path":"notes.txt"}`}); isImage {
		test.Error("a text file was taken for an image")
	}
}

// Each new pixel is the average of those it covers.
func TestScaleDownAverages(test *testing.T) {
	source := image.NewRGBA(image.Rect(0, 0, 2, 2))
	source.Set(0, 0, color.RGBA{R: 200, A: 255})
	source.Set(1, 0, color.RGBA{R: 0, A: 255})
	source.Set(0, 1, color.RGBA{R: 200, A: 255})
	source.Set(1, 1, color.RGBA{R: 0, A: 255})

	scaled := scaleDown(source, 1)

	if red, _, _, _ := scaled.At(0, 0).RGBA(); red>>8 != 100 || scaled.Bounds().Dx() != 1 {
		test.Errorf("red %d, width %d", red>>8, scaled.Bounds().Dx())
	}
}

// A small file can claim a huge picture; it is refused before decoding, as
// decoding it would take more memory than the machine has.
func TestHugeImageRefused(test *testing.T) {
	header := make([]byte, 13)
	binary.BigEndian.PutUint32(header[0:], 100_000)
	binary.BigEndian.PutUint32(header[4:], 100_000)
	header[8], header[9] = 8, 2 // 8-bit RGB

	chunk := append([]byte("IHDR"), header...)
	data := append([]byte("\x89PNG\r\n\x1a\n\x00\x00\x00\x0d"), chunk...)
	data = binary.BigEndian.AppendUint32(data, crc32.ChecksumIEEE(chunk))

	directory := test.TempDir()
	writeTestFile(test, directory, "huge.png", string(data))

	if _, _, _, err := keepImageFile(directory, filepath.Join(directory, "huge.png"), 1280); err == nil || !strings.Contains(err.Error(), "larger than Focus decodes") {
		test.Errorf("huge image: %v", err)
	}
}

// A file cut short keeps a valid header but cannot be decoded; it is
// refused, as the model server would fail on it in every later request.
func TestTruncatedImageRefused(test *testing.T) {
	data := testPNG(test, 64, 64)
	truncated := data[:len(data)-16]

	if _, _, err := image.DecodeConfig(bytes.NewReader(truncated)); err != nil {
		test.Fatalf("the header should still read: %v", err)
	}

	directory := test.TempDir()

	if _, err := saveImage(directory, truncated); err == nil {
		test.Error("a truncated pasted image was kept")
	}

	writeTestFile(test, directory, "cut.png", string(truncated))

	if _, _, _, err := keepImageFile(directory, filepath.Join(directory, "cut.png"), 1280); err == nil {
		test.Error("a truncated image file was kept")
	}

	if entries, _ := os.ReadDir(imageFolder(directory)); len(entries) != 0 {
		test.Errorf("%d files kept", len(entries))
	}
}

// Saving leaves only the image under its name, no temporary file.
func TestSaveImageLeavesNoTemporaryFile(test *testing.T) {
	directory := test.TempDir()
	ref, err := saveImage(directory, testPNG(test, 8, 8))

	if err != nil {
		test.Fatal(err)
	}

	entries, _ := os.ReadDir(imageFolder(directory))

	if len(entries) != 1 || entries[0].Name() != ref.Name {
		test.Errorf("folder holds %v", entries)
	}
}
