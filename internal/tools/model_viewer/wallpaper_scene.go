package modelviewer

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"slices"
	"strconv"
	"sync"

	"github.com/klauspost/compress/zstd"

	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

// The file starts with a versioned header, followed by one zstd frame per resource and a final index frame.
const (
	wallpaperSceneMagic         = "NHDWALL1"
	wallpaperSceneHeaderSize    = 32
	wallpaperSceneMetadataLimit = 64 << 20
	wallpaperSceneResourceLimit = 1 << 30
	wallpaperSceneSizeLimit     = int64(64 << 30)
	wallpaperSceneResourceCount = 65536
)

type wallpaperSceneBlock struct {
	Offset int64 `json:"offset"`
	Size   int64 `json:"size"`
}

type wallpaperSceneBang struct {
	Character  string         `json:"character"`
	Form       string         `json:"form,omitempty"`
	Conditions ModelViewerDNF `json:"conditions"`
}

type wallpaperSceneMetadata struct {
	View              json.RawMessage       `json:"view"`
	Transport         json.RawMessage       `json:"transport"`
	Bangs             []wallpaperSceneBang  `json:"bangs,omitempty"`
	IndirectVariables []int                 `json:"indirectVariables,omitempty"`
	Resources         []wallpaperSceneBlock `json:"resources"`
}

// WallpaperScene holds a validated index of compressed viewer buffers. Only the buffers requested by the viewer
// are decoded, and no file is held open between reads so Windows can replace the saved scene.
type WallpaperScene struct {
	mu             sync.RWMutex
	filename       string
	fileInfo       os.FileInfo
	metadata       wallpaperSceneMetadata
	metadataOffset int64
}

func (t *Service) WriteWallpaperScene(ctx context.Context, output *os.File, source string, view json.RawMessage) error {
	transport, err := t.LoadModViewer(ctx, source)
	if err != nil {
		return err
	}
	defer func() { _, _ = t.CleanupModelViewer(ctx, transport.MemorySessionID) }()

	writer, err := newWallpaperSceneWriter(output, view, transport)
	if err != nil {
		return err
	}
	read := func(ctx context.Context, resource string) ([]byte, error) {
		location, err := url.Parse(resource)
		if err != nil {
			return nil, err
		}
		if location.Path == "/protocol/local" {
			release, err := diskio.Acquire(ctx, location.Query().Get("path"))
			if err != nil {
				return nil, err
			}
			defer release()
		}
		return t.ReadResource(ctx, resource)
	}
	return writer.write(ctx, read)
}

type wallpaperSceneWriter struct {
	output    *os.File
	encoder   *zstd.Encoder
	metadata  wallpaperSceneMetadata
	transport ModelViewerTransport
	offset    int64
	remaining int64
}

var errWallpaperDirectDDS = errors.New("wallpaper texture cannot use direct DDS")

func newWallpaperSceneWriter(
	output *os.File, view json.RawMessage, transport ModelViewerTransport,
) (*wallpaperSceneWriter, error) {
	encoder, err := zstd.NewWriter(
		nil,
		zstd.WithEncoderConcurrency(1),
		zstd.WithEncoderCRC(true),
		zstd.WithZeroFrames(true),
	)
	if err != nil {
		return nil, err
	}
	metadata := wallpaperSceneMetadata{View: view}
	for _, override := range transport.bangOverrides {
		metadata.Bangs = append(
			metadata.Bangs,
			wallpaperSceneBang{override.character, override.form, override.conditions},
		)
	}
	for index, variable := range transport.Variables {
		if variable.indirect {
			metadata.IndirectVariables = append(metadata.IndirectVariables, index)
		}
	}
	transport.MemorySessionID, transport.ModPath, transport.INIPath = "", "", ""
	transport.OpenedModPath, transport.PreviewPath, transport.INIs = "", nil, nil
	transport.OverlayMenus, transport.UIAssets = nil, ModelViewerUIAssets{}
	for i := range transport.Variables {
		transport.Variables[i].IconPath = ""
	}
	return &wallpaperSceneWriter{
		output: output, encoder: encoder, metadata: metadata, transport: transport, offset: wallpaperSceneHeaderSize,
		remaining: wallpaperSceneSizeLimit,
	}, nil
}

func (w *wallpaperSceneWriter) write(ctx context.Context, read func(context.Context, string) ([]byte, error)) error {
	if _, err := w.output.Seek(wallpaperSceneHeaderSize, io.SeekStart); err != nil {
		return err
	}
	type storedResource struct {
		id            string
		width, height uint32
	}
	type resourceKey struct {
		url      string
		encoding string
	}
	stored := make(map[resourceKey]storedResource)
	store := func(resource, encoding string) (storedResource, error) {
		if resource == "" {
			return storedResource{}, nil
		}
		key := resourceKey{resource, encoding}
		if entry, ok := stored[key]; ok {
			return entry, nil
		}
		if len(w.metadata.Resources) >= wallpaperSceneResourceCount {
			return storedResource{}, errors.New("wallpaper scene has too many resources")
		}
		if err := ctx.Err(); err != nil {
			return storedResource{}, err
		}
		data, err := read(ctx, resource)
		if encoding == "dds" {
			if err == nil {
				_, err = ParseDDS(data)
			}
			if err != nil && !infra.IsCancellationError(err) {
				return storedResource{}, errors.Join(errWallpaperDirectDDS, err)
			}
		}
		if err != nil {
			return storedResource{}, fmt.Errorf("read wallpaper scene resource: %w", err)
		}
		entry := storedResource{id: strconv.Itoa(len(w.metadata.Resources) + 1)}
		if encoding == "image" {
			image, _, err := infra.DecodeImage(bytes.NewReader(data))
			if err != nil {
				return storedResource{}, fmt.Errorf("decode wallpaper texture: %w", err)
			}
			rgba := imageToNRGBA(image)
			entry.width, entry.height = uint32(rgba.Rect.Dx()), uint32(rgba.Rect.Dy())
			data = rgba.Pix
		}
		if int64(len(data)) > min(w.remaining, wallpaperSceneResourceLimit) {
			return storedResource{}, errors.New("wallpaper scene exceeds the size limit")
		}
		w.remaining -= int64(len(data))
		block, err := w.writeBlock(ctx, data)
		if err != nil {
			return storedResource{}, err
		}
		w.metadata.Resources = append(w.metadata.Resources, block)
		stored[key] = entry
		return entry, nil
	}
	transport := &w.transport
	for _, key := range slices.Sorted(maps.Keys(transport.Textures)) {
		texture := transport.Textures[key]
		if texture.Encoding == "dds" && (texture.URL == texture.FallbackURL ||
			texture.Width == 0 || texture.Height == 0 || texture.MipCount == 0) {
			texture.URL = ""
		}
		direct, directErr := store(texture.URL, texture.Encoding)
		if directErr != nil && (!errors.Is(directErr, errWallpaperDirectDDS) || texture.FallbackURL == "") {
			return fmt.Errorf("wallpaper texture %q: %w", key, directErr)
		}
		var fallback storedResource
		if direct.id == "" {
			var err error
			fallback, err = store(texture.FallbackURL, "image")
			if err != nil {
				return fmt.Errorf("wallpaper texture %q fallback: %w", key, errors.Join(directErr, err))
			}
		}
		texture.URL, texture.FallbackURL = direct.id, fallback.id
		if texture.Encoding == "image" {
			texture.Encoding, texture.Width, texture.Height = "rgba8", direct.width, direct.height
		}
		texture.FallbackWidth, texture.FallbackHeight = fallback.width, fallback.height
		transport.Textures[key] = texture
	}
	if err := rewriteWallpaperGeometryURLs(transport, func(resource *string) error {
		entry, err := store(*resource, "")
		*resource = entry.id
		return err
	}); err != nil {
		return err
	}
	var err error
	w.metadata.Transport, err = json.Marshal(transport)
	if err != nil {
		return err
	}
	data, err := json.Marshal(w.metadata)
	if err != nil {
		return err
	}
	if len(data) > wallpaperSceneMetadataLimit {
		return errors.New("wallpaper scene metadata exceeds the size limit")
	}
	metadata, err := w.writeBlock(ctx, data)
	if err != nil {
		return err
	}
	var header [wallpaperSceneHeaderSize]byte
	copy(header[:8], wallpaperSceneMagic)
	binary.LittleEndian.PutUint64(header[8:], uint64(metadata.Offset))
	binary.LittleEndian.PutUint64(header[16:], uint64(metadata.Size))
	binary.LittleEndian.PutUint64(header[24:], uint64(w.offset))
	_, err = w.output.WriteAt(header[:], 0)
	return err
}

func (w *wallpaperSceneWriter) writeBlock(ctx context.Context, data []byte) (wallpaperSceneBlock, error) {
	release, err := diskio.Acquire(ctx, w.output.Name())
	if err != nil {
		return wallpaperSceneBlock{}, err
	}
	defer release()
	w.encoder.ResetContentSize(w.output, int64(len(data)))
	if _, err = io.Copy(w.encoder, modelViewerContextReader{ctx: ctx, reader: bytes.NewReader(data)}); err != nil {
		return wallpaperSceneBlock{}, errors.Join(err, w.encoder.Close())
	}
	if err := w.encoder.Close(); err != nil {
		return wallpaperSceneBlock{}, err
	}
	block := wallpaperSceneBlock{Offset: w.offset, Size: int64(len(data))}
	w.offset, err = w.output.Seek(0, io.SeekCurrent)
	return block, err
}

func OpenWallpaperScene(ctx context.Context, filename string) (*WallpaperScene, json.RawMessage, error) {
	release, err := diskio.Acquire(ctx, filename)
	if err != nil {
		return nil, nil, err
	}
	defer release()
	file, err := os.Open(filename)
	if err != nil {
		return nil, nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, nil, err
	}
	var header [wallpaperSceneHeaderSize]byte
	if _, err := io.ReadFull(file, header[:]); err != nil {
		return nil, nil, err
	}
	offset := int64(binary.LittleEndian.Uint64(header[8:]))
	size := int64(binary.LittleEndian.Uint64(header[16:]))
	end := int64(binary.LittleEndian.Uint64(header[24:]))
	if string(header[:8]) != wallpaperSceneMagic || offset <= wallpaperSceneHeaderSize || offset >= end ||
		size <= 0 || size > wallpaperSceneMetadataLimit || end != info.Size() {
		return nil, nil, errors.New("invalid wallpaper scene header")
	}
	data, err := readWallpaperSceneBlock(ctx, file, wallpaperSceneBlock{Offset: offset, Size: size}, end)
	if err != nil {
		return nil, nil, fmt.Errorf("read wallpaper scene metadata: %w", err)
	}
	scene := &WallpaperScene{filename: filename, fileInfo: info, metadataOffset: offset}
	if err := json.Unmarshal(data, &scene.metadata); err != nil {
		return nil, nil, fmt.Errorf("decode wallpaper scene metadata: %w", err)
	}
	if err := scene.validate(); err != nil {
		return nil, nil, err
	}
	view := scene.metadata.View
	scene.metadata.View = nil
	return scene, view, nil
}

func (s *WallpaperScene) validate() error {
	m := &s.metadata
	if len(m.View) == 0 || string(m.View) == "null" || len(m.Transport) == 0 ||
		len(m.Resources) == 0 || len(m.Resources) > wallpaperSceneResourceCount ||
		m.Resources[0].Offset != wallpaperSceneHeaderSize {
		return errors.New("invalid wallpaper scene metadata")
	}
	remaining := wallpaperSceneSizeLimit
	previous := int64(wallpaperSceneHeaderSize - 1)
	for _, block := range m.Resources {
		if block.Offset <= previous || block.Offset >= s.metadataOffset ||
			block.Size < 0 || block.Size > min(remaining, wallpaperSceneResourceLimit) {
			return errors.New("invalid wallpaper scene resource range")
		}
		previous = block.Offset
		remaining -= block.Size
	}
	return nil
}

func readWallpaperSceneBlock(
	ctx context.Context,
	file io.ReaderAt,
	block wallpaperSceneBlock,
	end int64,
) ([]byte, error) {
	var data []byte
	err := decodeWallpaperSceneBlock(ctx, file, block, end, func(reader io.Reader) error {
		data = make([]byte, int(block.Size))
		_, err := io.ReadFull(reader, data)
		return err
	})
	return data, err
}

func decodeWallpaperSceneBlock(
	ctx context.Context, file io.ReaderAt, block wallpaperSceneBlock, end int64, consume func(io.Reader) error,
) error {
	compressed := io.NewSectionReader(file, block.Offset, end-block.Offset)
	var prefix [zstd.HeaderMaxSize]byte
	n, err := compressed.ReadAt(prefix[:], 0)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	var header zstd.Header
	if err := header.Decode(prefix[:n]); err != nil {
		return err
	}
	if header.Skippable || (block.Size != 0 && !header.HasCheckSum) ||
		(header.HasFCS && header.FrameContentSize != uint64(block.Size)) ||
		(!header.HasFCS && block.Size >= 256) {
		return errors.New("invalid wallpaper scene zstd frame")
	}
	decoder, err := zstd.NewReader(compressed, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(64<<20))
	if err != nil {
		return err
	}
	defer decoder.Close()
	reader := modelViewerContextReader{ctx: ctx, reader: decoder}
	if err := consume(reader); err != nil {
		return err
	}
	var extra [1]byte
	if _, err := io.ReadFull(reader, extra[:]); !errors.Is(err, io.EOF) {
		return errors.Join(errors.New("invalid end of wallpaper scene block"), err)
	}
	return nil
}

func (s *WallpaperScene) ValidateResources(ctx context.Context) error {
	s.mu.RLock()
	defer s.mu.RUnlock()
	release, err := diskio.Acquire(ctx, s.filename)
	if err != nil {
		return err
	}
	defer release()
	file, err := os.Open(s.filename)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() != s.fileInfo.Size() || !os.SameFile(info, s.fileInfo) {
		return errors.New("wallpaper scene file was replaced")
	}
	for i, block := range s.metadata.Resources {
		end := s.metadataOffset
		if i+1 < len(s.metadata.Resources) {
			end = s.metadata.Resources[i+1].Offset
		}
		if err := decodeWallpaperSceneBlock(ctx, file, block, end, func(reader io.Reader) error {
			_, err := io.CopyN(io.Discard, reader, block.Size)
			return err
		}); err != nil {
			return fmt.Errorf("validate wallpaper resource %d: %w", i+1, err)
		}
	}
	return nil
}

func (s *WallpaperScene) read(ctx context.Context, index int) ([]byte, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if s.filename == "" {
		return nil, context.Canceled
	}
	release, err := diskio.Acquire(ctx, s.filename)
	if err != nil {
		return nil, err
	}
	defer release()
	file, err := os.Open(s.filename)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if info.Size() != s.fileInfo.Size() || !os.SameFile(info, s.fileInfo) {
		return nil, errors.New("wallpaper scene file was replaced")
	}
	end := s.metadataOffset
	if index+1 < len(s.metadata.Resources) {
		end = s.metadata.Resources[index+1].Offset
	}
	return readWallpaperSceneBlock(ctx, file, s.metadata.Resources[index], end)
}

// Promote moves the staged archive to its permanent path between resource reads. The previous scene is
// invalidated only when the replacement succeeds.
func (s *WallpaperScene) Promote(ctx context.Context, destination string, previous *WallpaperScene) error {
	if previous != nil {
		previous.mu.Lock()
		defer previous.mu.Unlock()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := platform.ReplaceAtomic(s.filename, destination); err != nil {
		return err
	}
	s.filename = destination
	if previous != nil {
		previous.filename = ""
	}
	return nil
}

func RemoveWallpaperScene(ctx context.Context, filename string, scene *WallpaperScene) error {
	if scene != nil {
		scene.mu.Lock()
		defer scene.mu.Unlock()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	err := os.Remove(filename)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if scene != nil {
		scene.filename = ""
	}
	return nil
}
