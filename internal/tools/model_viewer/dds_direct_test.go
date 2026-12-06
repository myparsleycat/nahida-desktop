package modelviewer

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/myparsleycat/ddsutil"

	"nahida.live/desktop/internal/infra"
)

func TestInspectModelViewerDDS(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body.dds")
	if err := os.WriteFile(path, encodeModelViewerBC1DDS(t, 4096, 2048, 3, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Format != "bc1-unorm" || metadata.Width != 4096 || metadata.Height != 2048 ||
		metadata.MipCount != 3 {
		t.Fatalf("metadata = %#v", metadata)
	}
}

func TestInspectModelViewerDDSReadsZstdResources(t *testing.T) {
	original := writeModelViewerDDSurface(
		t, 32, 16, ddsutil.BC7RgbaUnorm, bytes.Repeat([]byte{0x5a}, 16*8*4),
	)
	raw, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	compressed := original + ".zst"
	writeModelViewerZstdTestFile(t, compressed, raw)

	metadata, err := inspectModelViewerDDS(context.Background(), compressed)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Format != "bc7-unorm" || metadata.Width != 32 || metadata.Height != 16 {
		t.Fatalf("metadata = %#v", metadata)
	}
	fallback, err := prepareModelViewerDDSFallback(context.Background(), compressed, 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(fallback) == 0 || !bytes.HasPrefix(fallback, []byte{137, 80, 78, 71}) {
		t.Fatal("compressed DDS fallback was not decoded to PNG")
	}
}

func TestModelViewerDDSFormat(t *testing.T) {
	tests := map[ddsutil.ImageFormat]string{
		ddsutil.BC1RgbaUnorm:     "bc1-unorm",
		ddsutil.BC1RgbaUnormSrgb: "bc1-unorm-srgb",
		ddsutil.BC2RgbaUnorm:     "bc2-unorm",
		ddsutil.BC2RgbaUnormSrgb: "bc2-unorm-srgb",
		ddsutil.BC3RgbaUnorm:     "bc3-unorm",
		ddsutil.BC3RgbaUnormSrgb: "bc3-unorm-srgb",
		ddsutil.BC4RUnorm:        "bc4-unorm",
		ddsutil.BC4RSnorm:        "bc4-snorm",
		ddsutil.BC5RgUnorm:       "bc5-unorm",
		ddsutil.BC5RgSnorm:       "bc5-snorm",
		ddsutil.BC6hRgbUfloat:    "bc6h-ufloat",
		ddsutil.BC6hRgbSfloat:    "bc6h-sfloat",
		ddsutil.BC7RgbaUnorm:     "bc7-unorm",
		ddsutil.BC7RgbaUnormSrgb: "bc7-unorm-srgb",
	}
	for input, expected := range tests {
		if actual, ok := modelViewerDDSFormat(input); !ok || actual != expected {
			t.Errorf("modelViewerDDSFormat(%v) = %q, %t; want %q, true", input, actual, ok, expected)
		}
	}
}

func TestModelViewerLegacyBC4UDiffuseLoads(t *testing.T) {
	path := writeModelViewerDDSurface(t, 4, 4, ddsutil.BC4RUnorm, []byte{128, 128, 0, 0, 0, 0, 0, 0})
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := append(bytes.Clone(raw[:128]), raw[148:]...)
	copy(legacy[84:88], "BC4U")
	dir := t.TempDir()
	writeTextureFile(t, dir, "diffuse.dds", legacy)
	fixture := loadViewerFixture(t, dir, `[TextureOverrideBody]
ib = ResourceBodyIB
vb0 = ResourcePos
vb1 = ResourceTc
ps-t0 = ResourceBodyDiffuse
drawindexed = 3, 0, 0
[ResourceBodyDiffuse]
filename = diffuse.dds
`+viewerBodyResources)
	mesh := fixture.result.Meshes[0]
	texture, exists := fixture.result.Textures[texKey(mesh)]
	if !exists || texture.Format != "bc4-unorm" || texture.FallbackURL == "" {
		t.Fatalf("legacy BC4U diffuse missing: key=%q texture=%+v", texKey(mesh), texture)
	}
	fallback := readModelViewerProtocolBytes(t, fixture.protocol, texture.FallbackURL)
	decoded, err := png.Decode(bytes.NewReader(fallback))
	if err != nil {
		t.Fatal(err)
	}
	if pixel := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA); pixel != (color.NRGBA{128, 128, 128, 255}) {
		t.Fatalf("BC4U fallback pixel = %v; want opaque grayscale", pixel)
	}
}

func TestModelViewerLegacyBC5UInspects(t *testing.T) {
	path := writeModelViewerDDSurface(t, 4, 4, ddsutil.BC5RgUnorm, make([]byte, 16))
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	legacy := append(bytes.Clone(raw[:128]), raw[148:]...)
	copy(legacy[84:88], "BC5U")
	dir := t.TempDir()
	writeTextureFile(t, dir, "normal.dds", legacy)

	metadata, err := inspectModelViewerDDS(context.Background(), filepath.Join(dir, "normal.dds"))
	if err != nil || metadata.Format != "bc5-unorm" {
		t.Fatalf("metadata = %+v, err = %v", metadata, err)
	}
}

func TestPrepareModelViewerDDSPreviewCopiesCenteredCompressedBlocks(t *testing.T) {
	const width, height = uint32(32), uint32(16)
	blocksX, blocksY := (width+3)/4, (height+3)/4
	data := make([]byte, int(blocksX*blocksY*16))
	for y := range blocksY {
		for x := range blocksX {
			value := byte(y*blocksX + x)
			start := int((y*blocksX + x) * 16)
			for offset := range 16 {
				data[start+offset] = value
			}
		}
	}
	path := writeModelViewerDDSurface(t, width, height, ddsutil.BC7RgbaUnorm, data)
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := prepareModelViewerDDSPreviewWithLimit(context.Background(), path, metadata, 8)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := ddsutil.NewDdsReader(bytes.NewReader(preview), int64(len(preview)))
	if err != nil {
		t.Fatal(err)
	}
	actual := reader.Metadata()
	if actual.Width != 8 || actual.Height != 4 || actual.Mipmaps != 1 || actual.ImageFormat != ddsutil.BC7RgbaUnorm {
		t.Fatalf("preview metadata = %#v", actual)
	}
	surface, err := reader.ReadMip(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := append(bytes.Repeat([]byte{18}, 16), bytes.Repeat([]byte{22}, 16)...)
	if !bytes.Equal(surface.Data, want) {
		t.Fatalf("preview blocks = %v, want %v", surface.Data, want)
	}
}

func TestPrepareModelViewerDDSPreviewSamplesAcrossReadWindows(t *testing.T) {
	const width, height = uint32(65_536), uint32(4)
	blocksX := (width + 3) / 4
	data := make([]byte, int(blocksX*16))
	for x := range blocksX {
		data[x*16] = byte(x / 4096)
	}
	path := writeModelViewerDDSurface(t, width, height, ddsutil.BC7RgbaUnorm, data)
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := prepareModelViewerDDSPreviewWithLimit(context.Background(), path, metadata, 16)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := ddsutil.NewDdsReader(bytes.NewReader(preview), int64(len(preview)))
	if err != nil {
		t.Fatal(err)
	}
	surface, err := reader.ReadMip(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	want := []byte{0, 1, 2, 3}
	for block, expected := range want {
		if actual := surface.Data[block*16]; actual != expected {
			t.Fatalf("preview block %d = %d, want %d", block, actual, expected)
		}
	}
}

func TestPrepareModelViewerDDSPreviewReusesExistingMip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mipped.dds")
	if err := os.WriteFile(path, encodeModelViewerBC1DDS(t, 16, 16, 3, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	plan, needed := modelViewerDDSPreviewPlanFor(metadata, 8)
	if !needed || !plan.copyMip || plan.sourceMip != 1 || plan.width != 8 || plan.height != 8 {
		t.Fatalf("preview plan = %#v, needed=%t", plan, needed)
	}

	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	sourceReader, err := ddsutil.NewDdsReader(file, info.Size())
	if err != nil {
		t.Fatal(err)
	}
	source, err := sourceReader.ReadMip(0, 1)
	if err != nil {
		t.Fatal(err)
	}

	preview, err := prepareModelViewerDDSPreviewWithLimit(context.Background(), path, metadata, 8)
	if err != nil {
		t.Fatal(err)
	}
	previewReader, err := ddsutil.NewDdsReader(bytes.NewReader(preview), int64(len(preview)))
	if err != nil {
		t.Fatal(err)
	}
	actual, err := previewReader.ReadMip(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if actual.Width != 8 || actual.Height != 8 || !bytes.Equal(actual.Data, source.Data) {
		t.Fatalf("preview mip = %dx%d data=%v, source=%v", actual.Width, actual.Height, actual.Data, source.Data)
	}
}

func TestModelViewerDDSPreviewLimitResamplesWithoutStoredMip(t *testing.T) {
	options := modelViewerPayloadOptions{ddsPreviewMaxDimension: 2048, ddsPreviewPreferredDimension: 512}
	tests := []struct {
		name         string
		metadata     modelViewerDDSMetadata
		options      modelViewerPayloadOptions
		wantLimit    uint32
		wantResample bool
	}{
		{"stored mip fits", modelViewerDDSMetadata{Width: 4096, Height: 4096, MipCount: 13}, options, 512, false},
		{"mip chain stops early", modelViewerDDSMetadata{Width: 4096, Height: 4096, MipCount: 2}, options, 2048, true},
		{"no mips", modelViewerDDSMetadata{Width: 2048, Height: 2048, MipCount: 1}, options, 2048, true},
		{"already small", modelViewerDDSMetadata{Width: 512, Height: 256, MipCount: 1}, options, 2048, false},
		{
			"no preferred size",
			modelViewerDDSMetadata{Width: 4096, Height: 4096, MipCount: 1},
			modelViewerPayloadOptions{ddsPreviewMaxDimension: 2048},
			2048,
			false,
		},
	}
	for _, test := range tests {
		limit, resample := modelViewerDDSPreviewLimit(test.metadata, test.options)
		if limit != test.wantLimit || resample != test.wantResample {
			t.Errorf(
				"%s: limit=%d resample=%t, want %d %t",
				test.name, limit, resample, test.wantLimit, test.wantResample,
			)
		}
	}
}

func TestWriteModelViewerPayloadScalesMiplessDDSIntoFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mipless.dds")
	if err := os.WriteFile(path, encodeModelViewerBC1DDS(t, 16, 16, 1, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	protocol := infra.NewProtocol()
	transport := ModelViewerTransport{Textures: make(map[string]ModelViewerTextureTransport)}
	err = writeModelViewerPayload(
		context.Background(),
		NewWithOptions(Options{Protocol: protocol}),
		protocol.CreateMemorySession(),
		&transport,
		nil,
		map[string]modelViewerTexturePayload{
			"body": {Key: "body", Role: "diffuse", Path: path, DDS: &metadata},
		},
		modelViewerPayloadOptions{ddsPreviewMaxDimension: 2048, ddsPreviewPreferredDimension: 8},
	)
	if err != nil {
		t.Fatal(err)
	}
	texture := transport.Textures["body"]
	if texture.Encoding != "dds" || texture.Format != "bc1-unorm" || texture.URL != texture.FallbackURL ||
		texture.Width != 0 || texture.Height != 0 || texture.MipCount != 0 {
		t.Fatalf("transport texture = %#v", texture)
	}

	response := httptest.NewRecorder()
	protocol.ServeHTTP(response, httptest.NewRequest(http.MethodGet, texture.FallbackURL, nil))
	decoded, err := png.Decode(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if size := decoded.Bounds().Size(); size.X != 8 || size.Y != 8 {
		t.Fatalf("fallback size = %v, want 8x8", size)
	}
}

func TestWriteModelViewerPayloadDecodesMiplessEFMIDDS(t *testing.T) {
	mipless := filepath.Join(t.TempDir(), "mipless.dds")
	if err := os.WriteFile(mipless, encodeModelViewerBC1DDS(t, 16, 16, 1, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	mipped := filepath.Join(t.TempDir(), "mipped.dds")
	if err := os.WriteFile(mipped, encodeModelViewerBC1DDS(t, 16, 16, 5, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	textures := make(map[string]modelViewerTexturePayload)
	for key, path := range map[string]string{"mipless": mipless, "mipped": mipped} {
		metadata, err := inspectModelViewerDDS(context.Background(), path)
		if err != nil {
			t.Fatal(err)
		}
		textures[key] = modelViewerTexturePayload{Key: key, Role: "diffuse", Path: path, DDS: &metadata}
	}

	protocol := infra.NewProtocol()
	transport := ModelViewerTransport{
		MaterialProfile: "efmi",
		Textures:        make(map[string]ModelViewerTextureTransport),
	}
	err := writeModelViewerPayload(
		context.Background(),
		NewWithOptions(Options{Protocol: protocol}),
		protocol.CreateMemorySession(),
		&transport,
		nil,
		textures,
		modelViewerPayloadOptions{},
	)
	if err != nil {
		t.Fatal(err)
	}

	if texture := transport.Textures["mipless"]; texture.URL != texture.FallbackURL || texture.MipCount != 0 {
		t.Fatalf("mipless texture = %#v", texture)
	}
	if texture := transport.Textures["mipped"]; texture.URL == texture.FallbackURL || texture.MipCount != 5 {
		t.Fatalf("mipped texture = %#v", texture)
	}
}

func TestModelViewerTextureIsOutlineMask(t *testing.T) {
	filled := func(pixels ...[4]uint8) *image.NRGBA {
		rgba := image.NewNRGBA(image.Rect(0, 0, len(pixels), 1))
		for index, pixel := range pixels {
			copy(rgba.Pix[index*4:], pixel[:])
		}
		return rgba
	}
	white := [4]uint8{255, 255, 255, 255}
	green := [4]uint8{0, 255, 0, 255}
	tests := []struct {
		name  string
		image *image.NRGBA
		want  bool
	}{
		{"flat white with off regions", filled(white, white, white, green), true},
		{"gradient", filled(white, [4]uint8{128, 200, 90, 255}), false},
		{"authored alpha", filled(white, [4]uint8{255, 255, 255, 40}), false},
		{"mostly off", filled(green, green, green, white), false},
	}
	for _, test := range tests {
		if got := modelViewerTextureIsOutlineMask(test.image); got != test.want {
			t.Errorf("%s: got %t, want %t", test.name, got, test.want)
		}
	}
}

func TestPrepareModelViewerDDSPreviewDecimatesOddFinalMip(t *testing.T) {
	path := filepath.Join(t.TempDir(), "odd-mips.dds")
	if err := os.WriteFile(path, encodeModelViewerBC1DDS(t, 15, 9, 2, 1), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	preview, err := prepareModelViewerDDSPreviewWithLimit(context.Background(), path, metadata, 3)
	if err != nil {
		t.Fatal(err)
	}
	reader, err := ddsutil.NewDdsReader(bytes.NewReader(preview), int64(len(preview)))
	if err != nil {
		t.Fatal(err)
	}
	actual, err := reader.ReadMip(0, 0)
	if err != nil {
		t.Fatal(err)
	}
	if actual.Width != 3 || actual.Height != 2 || len(actual.Data) != 8 || actual.Data[0] != 0xff ||
		actual.Data[1] != 0xff {
		t.Fatalf("preview mip = %dx%d data=%v", actual.Width, actual.Height, actual.Data)
	}
}

func writeModelViewerDDSurface(
	tb testing.TB,
	width, height uint32,
	format ddsutil.ImageFormat,
	data []byte,
) string {
	tb.Helper()
	surface := &ddsutil.Surface{
		Width: width, Height: height, Depth: 1, Layers: 1, Mipmaps: 1, ImageFormat: format, Data: data,
	}
	dds, err := surface.ToDds()
	if err != nil {
		tb.Fatal(err)
	}
	var encoded bytes.Buffer
	if err = dds.Write(&encoded); err != nil {
		tb.Fatal(err)
	}
	path := filepath.Join(tb.TempDir(), "surface.dds")
	if err = os.WriteFile(path, encoded.Bytes(), 0o600); err != nil {
		tb.Fatal(err)
	}
	return path
}

func TestInspectModelViewerDDSMarksArrayForFallback(t *testing.T) {
	raw := encodeModelViewerBC1DDS(t, 4, 4, 1, 0)
	binary.LittleEndian.PutUint32(raw[140:144], 2)
	raw = append(raw, make([]byte, 8)...)
	path := filepath.Join(t.TempDir(), "array.dds")
	if err := os.WriteFile(path, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	if metadata.Format != "" || metadata.Width != 4 || metadata.Height != 4 || metadata.MipCount != 1 {
		t.Fatalf("metadata = %#v", metadata)
	}
}

func TestRunModelViewerTextureJobsKeepsDDSCompressed(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body.dds")
	if err := os.WriteFile(path, encodeModelViewerBC1DDS(t, 4, 4, 1, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	output, stats, err := runModelViewerTextureJobs(
		context.Background(),
		modelViewerTextureSettings{TextureFormat: "jpeg-safe", JPEGQuality: 85, MaterialProfile: "zzmi"},
		1,
		[]modelViewerTextureJob{{
			path:         path,
			resourceName: "BodyDiffuseInvertAlpha",
			keys:         []string{"body"},
			role:         "diffuse",
			canonicalKey: "body",
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	payload := output[0]["body"]
	if payload.DDS == nil || payload.DDS.Format != "bc1-unorm" || payload.Path != path || !payload.InvertAlpha {
		t.Fatalf("payload = %#v", payload)
	}
	if len(payload.Bytes) != 0 || stats.DirectDDS != 1 || stats.Decodes != 0 || stats.Encodes != 0 ||
		stats.PreparedImages != 0 {
		t.Fatalf("stats = %#v payload bytes=%d", stats, len(payload.Bytes))
	}
}

func TestRunModelViewerTextureJobsMarksDumpedCoverageMasks(t *testing.T) {
	dir := t.TempDir()
	mask := encodeModelViewerBC1DDS(t, 8, 8, 1, 1)
	binary.LittleEndian.PutUint16(mask[len(mask)-8:], 0xffff)
	tinted := encodeModelViewerBC1DDS(t, 8, 8, 1, 1)
	binary.LittleEndian.PutUint16(tinted[len(tinted)-8:], 0xf800)
	tests := []struct {
		name string
		file string
		raw  []byte
		role string
		want bool
	}{
		{"dumped mask", "Components-9 t=b9b6476d.dds", mask, "diffuse", true},
		{"authored map", "WingDiffuse.dds", mask, "diffuse", false},
		{"helper role", "Components-9 t=b9b6476e.dds", mask, "normal_map", false},
		{"colored dump", "Components-9 t=b9b6476f.dds", tinted, "diffuse", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(dir, test.file)
			if err := os.WriteFile(path, test.raw, 0o600); err != nil {
				t.Fatal(err)
			}
			output, _, err := runModelViewerTextureJobs(
				context.Background(),
				modelViewerTextureSettings{TextureFormat: "jpeg-safe", JPEGQuality: 85},
				1,
				[]modelViewerTextureJob{{path: path, keys: []string{"wing"}, role: test.role, canonicalKey: "wing"}},
			)
			if err != nil {
				t.Fatal(err)
			}
			if got := output[0]["wing"].CoverageMask; got != test.want {
				t.Fatalf("CoverageMask = %v, want %v", got, test.want)
			}
		})
	}
}

func TestRunModelViewerTextureJobsPreservesDetectedDDSAlphaInversion(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body.dds")
	if err := os.WriteFile(path, encodeModelViewerTransparentWhiteBC3DDS(t, 4, 4), 0o600); err != nil {
		t.Fatal(err)
	}
	output, stats, err := runModelViewerTextureJobs(
		context.Background(),
		modelViewerTextureSettings{TextureFormat: "jpeg-safe", JPEGQuality: 85},
		1,
		[]modelViewerTextureJob{{
			path:         path,
			resourceName: "BodyDiffuse",
			keys:         []string{"body"},
			role:         "diffuse",
			canonicalKey: "body",
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	payload := output[0]["body"]
	if payload.DDS == nil || payload.DDS.Format != "bc3-unorm" || !payload.InvertAlpha {
		t.Fatalf("payload = %#v", payload)
	}
	if stats.DirectDDS != 1 || stats.Decodes != 0 || stats.Encodes != 0 {
		t.Fatalf("stats = %#v", stats)
	}
	fallback, err := prepareModelViewerDDSFallback(context.Background(), path, 0)
	if err != nil {
		t.Fatal(err)
	}
	decoded, err := png.Decode(bytes.NewReader(fallback))
	if err != nil {
		t.Fatal(err)
	}
	if alpha := color.NRGBAModel.Convert(decoded.At(0, 0)).(color.NRGBA).A; alpha != 0 {
		t.Fatalf("fallback alpha = %d, want 0 before renderer inversion", alpha)
	}
}

func TestWriteModelViewerPayloadServesCompressedDDSPreview(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wide.dds")
	if err := os.WriteFile(path, encodeModelViewerBC1DDS(t, 4096, 4, 1, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	protocol := infra.NewProtocol()
	sessionID := protocol.CreateMemorySession()
	service := NewWithOptions(Options{Protocol: protocol})
	transport := ModelViewerTransport{Textures: make(map[string]ModelViewerTextureTransport)}
	var decodeChecks atomic.Int32
	modelViewerTextureIOHook = func() { decodeChecks.Add(1) }
	t.Cleanup(func() { modelViewerTextureIOHook = nil })
	if err = writeModelViewerPayload(
		context.Background(),
		service,
		sessionID,
		&transport,
		nil,
		map[string]modelViewerTexturePayload{
			"wide": {Key: "wide", Role: "diffuse", Path: path, DDS: &metadata},
		},
		modelViewerPayloadOptions{ddsPreviewMaxDimension: modelViewerDDSPreviewMaxDimension},
	); err != nil {
		t.Fatal(err)
	}
	texture := transport.Textures["wide"]
	if texture.Encoding != "dds" || texture.Width != 2048 || texture.Height != 2 || texture.MipCount != 1 ||
		!strings.Contains(texture.URL, "/protocol/memory/") {
		t.Fatalf("transport texture = %#v", texture)
	}
	if decodeChecks.Load() != 0 {
		t.Fatal("DDS preview decoded pixels eagerly")
	}

	request := httptest.NewRequest(http.MethodGet, texture.URL, nil)
	response := httptest.NewRecorder()
	protocol.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/octet-stream" {
		t.Fatalf("preview status=%d type=%q", response.Code, response.Header().Get("Content-Type"))
	}
	reader, err := ddsutil.NewDdsReader(bytes.NewReader(response.Body.Bytes()), int64(response.Body.Len()))
	if err != nil {
		t.Fatal(err)
	}
	actual := reader.Metadata()
	if actual.Width != 2048 || actual.Height != 2 || actual.Mipmaps != 1 ||
		actual.ImageFormat != ddsutil.BC1RgbaUnorm {
		t.Fatalf("preview metadata = %#v", actual)
	}
	if decodeChecks.Load() != 0 {
		t.Fatal("DDS preview decoded compressed pixels")
	}
}

func TestWriteModelViewerPayloadKeepsLargeDDSDirectWhenPreviewDisabled(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wide.dds")
	if err := os.WriteFile(path, encodeModelViewerBC1DDS(t, 4096, 4, 1, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	protocol := infra.NewProtocol()
	sessionID := protocol.CreateMemorySession()
	service := NewWithOptions(Options{Protocol: protocol})
	transport := ModelViewerTransport{Textures: make(map[string]ModelViewerTextureTransport)}
	if err = writeModelViewerPayload(
		context.Background(),
		service,
		sessionID,
		&transport,
		nil,
		map[string]modelViewerTexturePayload{
			"wide": {Key: "wide", Role: "diffuse", Path: path, DDS: &metadata},
		},
		modelViewerPayloadOptions{},
	); err != nil {
		t.Fatal(err)
	}

	texture := transport.Textures["wide"]
	if texture.Encoding != "dds" || texture.Width != 4096 || texture.Height != 4 || texture.MipCount != 1 ||
		!strings.Contains(texture.URL, "/protocol/local?") {
		t.Fatalf("transport texture = %#v", texture)
	}
}

func TestWriteModelViewerPayloadKeepsCoverageMaskOnlyOnEffectCards(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wing.dds")
	if err := os.WriteFile(path, encodeModelViewerBC1DDS(t, 4, 4, 1, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	quad := []float32{0, 0, 1, 0, 1, 1, 0, 1}
	tests := []struct {
		name  string
		quads int
		want  bool
	}{
		{"mirrored surface", 1, false},
		{"repeated cards", 2, true},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			var mesh modelViewerMeshPayload
			for card := range test.quads {
				first := uint32(card * 4)
				mesh.Indices = append(mesh.Indices, first, first+1, first+2, first, first+2, first+3)
				mesh.UVs = append(mesh.UVs, quad...)
				mesh.Positions = append(mesh.Positions, make([]float32, 12)...)
			}
			mesh.SourceIndices = make([]uint32, len(mesh.Indices)/3)
			key := "wing"
			protocol := infra.NewProtocol()
			sessionID := protocol.CreateMemorySession()
			transport := ModelViewerTransport{
				Textures: make(map[string]ModelViewerTextureTransport),
				Meshes:   []ModelViewerMeshTransport{{ID: "mesh", TexKey: &key}},
			}
			err := writeModelViewerPayload(
				context.Background(),
				NewWithOptions(Options{Protocol: protocol}),
				sessionID,
				&transport,
				[]modelViewerMeshPayload{mesh},
				map[string]modelViewerTexturePayload{
					key: {Key: key, Role: "diffuse", Path: path, DDS: &metadata, CoverageMask: true},
				},
				modelViewerPayloadOptions{},
			)
			if err != nil {
				t.Fatal(err)
			}
			if got := transport.Textures[key].CoverageMask; got != test.want {
				t.Fatalf("CoverageMask = %v, want %v", got, test.want)
			}
		})
	}
}

func TestWriteModelViewerPayloadDefersDDSFallback(t *testing.T) {
	path := filepath.Join(t.TempDir(), "body.dds")
	if err := os.WriteFile(path, encodeModelViewerBC1DDS(t, 4, 4, 1, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	metadata, err := inspectModelViewerDDS(context.Background(), path)
	if err != nil {
		t.Fatal(err)
	}
	protocol := infra.NewProtocol()
	sessionID := protocol.CreateMemorySession()
	service := NewWithOptions(Options{Protocol: protocol})
	transport := ModelViewerTransport{Textures: make(map[string]ModelViewerTextureTransport)}
	var decodeChecks atomic.Int32
	modelViewerTextureIOHook = func() { decodeChecks.Add(1) }
	t.Cleanup(func() { modelViewerTextureIOHook = nil })
	err = writeModelViewerPayload(
		context.Background(),
		service,
		sessionID,
		&transport,
		nil,
		map[string]modelViewerTexturePayload{
			"body": {Key: "body", Role: "diffuse", Path: path, DDS: &metadata, InvertAlpha: true},
		},
		modelViewerPayloadOptions{},
	)
	if err != nil {
		t.Fatal(err)
	}
	texture := transport.Textures["body"]
	if texture.Encoding != "dds" || texture.Format != "bc1-unorm" || texture.FallbackURL == "" ||
		!texture.InvertAlpha || !strings.Contains(texture.URL, "/protocol/local?") {
		t.Fatalf("transport texture = %#v", texture)
	}
	if decodeChecks.Load() != 0 {
		t.Fatal("DDS fallback decoded eagerly")
	}

	request := httptest.NewRequest(http.MethodGet, texture.FallbackURL, nil)
	response := httptest.NewRecorder()
	protocol.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "image/png" ||
		!strings.HasPrefix(response.Body.String(), "\x89PNG") {
		t.Fatalf(
			"fallback status=%d type=%q body=%x",
			response.Code,
			response.Header().Get("Content-Type"),
			response.Body.Bytes(),
		)
	}
	if decodeChecks.Load() == 0 {
		t.Fatal("DDS fallback was not decoded on demand")
	}
}
