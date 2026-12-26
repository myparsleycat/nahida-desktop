package modelviewer

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"nahida.live/desktop/internal/appdata"
	"nahida.live/desktop/internal/diskio"
	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/platform"
)

// characterMotionIndexJSON lists the hosted motion file of each character with its size and SHA-256.
//
//go:embed character_motion_index.json
var characterMotionIndexJSON []byte

const (
	characterMotionBaseURL = "https://nhd-public.nahida.live/desktop/character-motion/"
	// characterMotionMaxGLB bounds the decompressed size of a motion file.
	characterMotionMaxGLB = 256 << 20
	// characterMotionMaxFPS bounds the sample rate a motion file may declare.
	characterMotionMaxFPS = 240
	// characterMotionCacheMax caps parsed motions kept in memory so reopening the same character is instant without
	// holding unbounded RAM.
	characterMotionCacheMax = 2
	characterMotionCacheTTL = 2 * time.Minute
)

type characterMotionCacheKey struct {
	game   string
	id     string
	sha256 string
	path   string
}

type cachedCharacterMotion struct {
	key     characterMotionCacheKey
	modTime time.Time
	motion  *CharacterMotion
}

func (t *Service) cachedMotion(key characterMotionCacheKey, expectedSize int64) (*CharacterMotion, bool) {
	t.motionCacheMu.Lock()
	idx := slices.IndexFunc(t.motionCache, func(entry cachedCharacterMotion) bool { return entry.key == key })
	if idx < 0 {
		t.motionCacheMu.Unlock()
		return nil, false
	}
	seen := t.motionCache[idx]
	t.motionCacheMu.Unlock()

	info, err := os.Stat(key.path)

	t.motionCacheMu.Lock()
	defer t.motionCacheMu.Unlock()
	idx = slices.IndexFunc(t.motionCache, func(entry cachedCharacterMotion) bool { return entry.key == key })
	if idx < 0 {
		return nil, false
	}
	entry := t.motionCache[idx]
	if err != nil || info.Size() != expectedSize || !info.ModTime().Equal(entry.modTime) {
		if entry.motion == seen.motion {
			t.motionCache = slices.Delete(t.motionCache, idx, idx+1)
		}
		return nil, false
	}
	if idx > 0 {
		copy(t.motionCache[1:idx+1], t.motionCache[:idx])
		t.motionCache[0] = entry
	}
	t.resetMotionCacheTimerLocked()
	return entry.motion, true
}

func (t *Service) storeCachedMotion(key characterMotionCacheKey, motion *CharacterMotion) {
	info, err := os.Stat(key.path)
	if err != nil {
		return
	}
	entry := cachedCharacterMotion{key: key, modTime: info.ModTime(), motion: motion}

	t.motionCacheMu.Lock()
	defer t.motionCacheMu.Unlock()
	if t.motionCacheClosed {
		return
	}
	if idx := slices.IndexFunc(
		t.motionCache,
		func(cached cachedCharacterMotion) bool { return cached.key == key },
	); idx >= 0 {
		t.motionCache = slices.Delete(t.motionCache, idx, idx+1)
	}
	t.motionCache = append([]cachedCharacterMotion{entry}, t.motionCache...)
	if len(t.motionCache) > characterMotionCacheMax {
		clear(t.motionCache[characterMotionCacheMax:])
		t.motionCache = t.motionCache[:characterMotionCacheMax]
	}
	t.resetMotionCacheTimerLocked()
}

func (t *Service) resetMotionCacheTimerLocked() {
	if t.motionCacheTimer != nil {
		t.motionCacheTimer.Stop()
	}
	t.motionCacheGen++
	gen := t.motionCacheGen
	t.motionCacheTimer = time.AfterFunc(characterMotionCacheTTL, func() {
		t.motionCacheMu.Lock()
		if t.motionCacheGen == gen {
			t.motionCacheTimer = nil
			t.motionCache = nil
		}
		t.motionCacheMu.Unlock()
	})
}

func (t *Service) closeCharacterMotionCache() {
	t.motionCacheMu.Lock()
	t.motionCacheClosed = true
	t.motionCacheGen++
	if t.motionCacheTimer != nil {
		t.motionCacheTimer.Stop()
		t.motionCacheTimer = nil
	}
	t.motionCache = nil
	t.motionCacheMu.Unlock()
}

type characterFileEntry struct {
	File   string `json:"file"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// valid reports whether the entry names a file below its cache folder with a size.
func (e characterFileEntry) valid() bool {
	clean := path.Clean(e.File)
	return clean == e.File && !path.IsAbs(clean) && !strings.HasPrefix(clean, "../") && clean != ".." && e.Size > 0
}

var characterMotionIndex = sync.OnceValues(func() (map[string]map[string]characterFileEntry, error) {
	var index struct {
		Format     int                                      `json:"format"`
		Characters map[string]map[string]characterFileEntry `json:"characters"`
	}
	if err := json.Unmarshal(characterMotionIndexJSON, &index); err != nil {
		return nil, fmt.Errorf("parse character motion index: %w", err)
	}
	if index.Format != 1 {
		return nil, fmt.Errorf("unsupported character motion index format %d", index.Format)
	}
	return index.Characters, nil
})

func characterMotionLookup(game, id string) (characterFileEntry, bool) {
	index, err := characterMotionIndex()
	if err != nil {
		return characterFileEntry{}, false
	}
	entry, ok := index[strings.ToLower(game)][id]
	return entry, ok
}

// HasCharacterMotion reports whether game motions exist for the character id of game (GIMI, SRMI, ZZMI, WWMI or
// EFMI).
func HasCharacterMotion(ctx context.Context, game, id string) bool {
	if files, _ := ctx.Value(wallpaperCharacterKey{}).(wallpaperCharacterFiles); files.directory != "" {
		return files.character(game, id).Motion != ""
	}
	_, ok := characterMotionLookup(game, id)
	return ok
}

// CharacterFileProgress receives the progress of a character data file: done of its size bytes, which falls back
// when a download restarts. cached marks a file read from the cache without a download.
type CharacterFileProgress func(file string, done, size int64, cached bool)

type characterDownloadKey struct{}

// Declining one file cancels its download but still allows other files to be read from the cache.
var ErrCharacterDownloadDeclined = fmt.Errorf("character download declined: %w", context.Canceled)

func WithCharacterDownloadApproval(ctx context.Context, approve func(context.Context) bool) context.Context {
	return context.WithValue(ctx, characterDownloadKey{}, approve)
}

// LoadCharacterMotion returns the motions of the character id of game, downloading its file into the app data
// cache when the cache does not hold it yet. progress may be nil.
func (t *Service) LoadCharacterMotion(
	ctx context.Context,
	game, id string,
	progress CharacterFileProgress,
) (*CharacterMotion, error) {
	files, _ := ctx.Value(wallpaperCharacterKey{}).(wallpaperCharacterFiles)
	if files.directory != "" {
		data, err := readWallpaperCharacterFile(ctx, files.directory, files.character(game, id).Motion, 128<<20)
		if err != nil {
			return nil, fmt.Errorf("load wallpaper motion for %s/%s: %w", game, id, err)
		}
		motion, err := t.parseCharacterMotion(data, game)
		if err != nil {
			return nil, err
		}
		if name := files.character(game, id).Props; name != "" {
			data, err := readWallpaperCharacterFile(ctx, files.directory, name, 128<<20)
			if err != nil {
				return nil, fmt.Errorf("load wallpaper props for %s/%s: %w", game, id, err)
			}
			if err := t.readProps(motion, data, strings.TrimSuffix(name, ".asset")); err != nil {
				return nil, fmt.Errorf("parse wallpaper props for %s/%s: %w", game, id, err)
			}
		}
		return motion, nil
	}
	entry, ok := characterMotionLookup(game, id)
	if !ok {
		return nil, fmt.Errorf("no character motion for %s/%s", game, id)
	}
	if !entry.valid() {
		return nil, fmt.Errorf("invalid character motion entry %q", entry.File)
	}
	if t.appData == nil {
		return nil, errors.New("character motion cache is not available")
	}
	t.motionPrune.Do(func() {
		t.motionFiles <- struct{}{}
		defer func() { <-t.motionFiles }()
		t.pruneCharacterMotionCache()
	})
	destination, err := t.appData.Resolve(filepath.Join(appdata.CharacterMotionDir, filepath.FromSlash(entry.File)))
	if err != nil {
		return nil, err
	}
	cacheKey := characterMotionCacheKey{
		game: strings.ToUpper(game), id: id, sha256: strings.ToLower(entry.SHA256), path: destination,
	}
	// Wallpaper capture needs the raw compressed bytes passed to files.record, so bypass the parsed cache then.
	if files.record == nil {
		if cached, hit := t.cachedMotion(cacheKey, entry.Size); hit {
			if progress != nil {
				progress(entry.File, entry.Size, entry.Size, true)
			}
			return cached, nil
		}
	}
	data, err := t.cachedCharacterFile(ctx, t.motionFiles, characterMotionBaseURL, entry, destination, progress)
	if err != nil {
		return nil, infra.AnnotateError(err, infra.Diagnostic{
			Operation: "load-character-motion",
			Fields: map[string]any{
				"game": game, "character": id, "path": destination,
				"url": infra.SanitizeLogURL(characterMotionBaseURL + entry.File),
			},
		})
	}
	motion, err := t.parseCharacterMotion(data, game)
	if err != nil {
		return nil, fmt.Errorf("parse character motion %s: %w", destination, err)
	}
	if original, ok := characterOriginalLookup(game, id); ok && original.Props != nil {
		if err := t.loadCharacterProps(ctx, motion, *original.Props, progress); err != nil {
			err = fmt.Errorf("load character props %s/%s (%s): %w", game, id, original.Props.File, err)
			if files.record != nil || ctx.Err() != nil {
				return nil, err
			}
			if t.log != nil && !infra.IsCancellationError(err) {
				t.log.Warn(err, "ModelViewer.characterMotion")
			}
			return motion, nil
		}
	}
	t.storeCachedMotion(cacheKey, motion)
	return motion, nil
}

// cachedCharacterFile returns the verified file of entry below baseURL, downloading it to destination when the
// cached copy is missing or does not match the entry, and reports its progress to progress when that is not nil.
// gate admits one download at a time per cache. A download replaces the cached file atomically, so the cache is
// read without waiting for downloads.
func (t *Service) cachedCharacterFile(
	ctx context.Context,
	gate chan struct{},
	baseURL string,
	entry characterFileEntry,
	destination string,
	progress CharacterFileProgress,
) ([]byte, error) {
	files, _ := ctx.Value(wallpaperCharacterKey{}).(wallpaperCharacterFiles)
	report := func(done int64, cached bool) {
		if progress != nil {
			progress(entry.File, done, entry.Size, cached)
		}
	}
	if data, err := readCachedCharacterFile(ctx, destination, entry); err == nil {
		report(entry.Size, true)
		return files.capture(ctx, entry, data)
	}
	if t.download == nil {
		return nil, errors.New("character data download is not available")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// Wait for the viewer before taking the download slot shared by all windows.
	if approve, _ := ctx.Value(characterDownloadKey{}).(func(context.Context) bool); approve != nil && !approve(ctx) {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		return nil, ErrCharacterDownloadDeclined
	}

	select {
	case gate <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	defer func() { <-gate }()
	// Another viewer may have downloaded the file while this one waited.
	if data, err := readCachedCharacterFile(ctx, destination, entry); err == nil {
		report(entry.Size, true)
		return files.capture(ctx, entry, data)
	}
	var done int64
	report(0, false)
	err := t.download.File(ctx, infra.DownloadRequest{
		URL: baseURL + entry.File, Destination: destination, Size: entry.Size, MaxSize: entry.Size,
		Progress: func(bytes int64) {
			done += bytes
			report(done, false)
		},
	})
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", entry.File, err)
	}
	data, err := readCachedCharacterFile(ctx, destination, entry)
	if err != nil {
		if ctx.Err() == nil {
			_ = os.Remove(destination)
		}
		return nil, err
	}
	report(entry.Size, false)
	return files.capture(ctx, entry, data)
}

// readCachedCharacterFile reads destination under a disk slot and checks it against entry.
func readCachedCharacterFile(ctx context.Context, destination string, entry characterFileEntry) ([]byte, error) {
	release, err := diskio.Acquire(ctx, destination)
	if err != nil {
		return nil, err
	}
	defer release()
	data, err := os.ReadFile(destination)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", entry.File, err)
	}
	if err := verifyCharacterFile(data, entry); err != nil {
		return nil, err
	}
	return data, nil
}

func (t *Service) pruneCharacterMotionCache() {
	index, err := characterMotionIndex()
	if err != nil {
		return
	}
	dir, err := t.appData.Resolve(appdata.CharacterMotionDir)
	if err != nil {
		t.log.Warn(fmt.Sprintf("Character motion cache could not be resolved: %v", err), "ModelViewer.characterMotion")
		return
	}
	var keep []string
	for _, entries := range index {
		for _, entry := range entries {
			keep = append(keep, filepath.Join(dir, filepath.FromSlash(entry.File)))
		}
	}
	if err := pruneCharacterCache(dir, keep); err != nil {
		t.log.Warn(fmt.Sprintf("Character motion cache %s was not fully pruned: %v", dir, err),
			"ModelViewer.characterMotion")
	}
}

// pruneCharacterCache removes the files in the folders of dir that keep does not name: the files of an earlier index
// and unfinished downloads. It must not run while a file of the cache downloads.
func pruneCharacterCache(dir string, keep []string) error {
	games, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	retained := make(map[string]struct{}, len(keep))
	for _, path := range keep {
		key := platform.PathFoldKey(path)
		if key == "" {
			return fmt.Errorf("cannot normalize character cache path %q", path)
		}
		retained[key] = struct{}{}
	}
	var errs []error
	for _, game := range games {
		if !game.IsDir() {
			continue
		}
		gameDir := filepath.Join(dir, game.Name())
		files, err := os.ReadDir(gameDir)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		for _, entry := range files {
			file := filepath.Join(gameDir, entry.Name())
			key := platform.PathFoldKey(file)
			if _, ok := retained[key]; ok || key == "" || !entry.Type().IsRegular() {
				continue
			}
			if err := os.Remove(file); err != nil {
				errs = append(errs, err)
			}
		}
	}
	return errors.Join(errs...)
}

func verifyCharacterFile(data []byte, entry characterFileEntry) error {
	if int64(len(data)) != entry.Size {
		return fmt.Errorf("%s size is %d, expected %d", entry.File, len(data), entry.Size)
	}
	sum := sha256.Sum256(data)
	if !strings.EqualFold(hex.EncodeToString(sum[:]), entry.SHA256) {
		return fmt.Errorf("%s SHA-256 does not match its index entry", entry.File)
	}
	return nil
}

// CharacterMotion is a character's skeleton, reference meshes and clips, in the space of the game's mods.
type CharacterMotion struct {
	Game      string
	Character string
	// FPS is the rate every clip is sampled at.
	FPS   float64
	Clips []CharacterMotionClip
	// Morphs lists the meshes whose shape keys some clip drives, with their keys in order.
	Morphs  []CharacterMotionMorph
	Props   *CharacterOriginal
	propRig *propRig

	nodes []motionNode
	// nodeOrder lists node indices with every parent before its children, built by readNodes.
	nodeOrder []int
	// names holds each node's name, or "" for one without.
	names []string
	// toMod takes the skeleton's mesh space to mod space and fromMod back.
	toMod, fromMod motionAffine
	// restInv is each node's rest world matrix inverted and followed by the mesh-to-world bind.
	restInv []motionAffine
	// unit is how many mod-space units make a metre; zero counts as one.
	unit float64
	refs []motionReference
	// skins lists the joint nodes of each skin in palette order.
	skins          [][]int
	drawReferences map[MotionDraw]MotionReference
	// stowKept marks the joints most clips put away, which no clip or part of one puts away.
	stowKept []bool
}

// CharacterMotionClip is a clip sampled at its motion's FPS.
type CharacterMotionClip struct {
	Name  string
	Group string
	Loop  bool
	// LoopStart is the frame a looping clip continues from at the end of its loop section: its last frame, or LoopEnd.
	LoopStart int
	// LoopEnd, when above LoopStart, ends the loop section: playback that reaches it returns to LoopStart, and the
	// frames from LoopEnd on, the clip's end part, play only after a seek into them.
	LoopEnd int
	// LoopEntry is the frame of the loop section the start part continues into, from LoopStart up to LoopEnd.
	LoopEntry int
	// Seamless marks a clip that does not loop but ends on the pose it starts from, so it repeats without a jump.
	Seamless bool
	Frames   int

	channels []motionChannel
	// carry lazily computes per-channel seam step limits on first seam evaluation; nil for hand-built clips.
	carry  *motionCarryLimits
	morphs []motionMorphChannel
	// stowed marks, by node, the nodes the clip puts out of sight, or is nil when it puts none away. partStowed holds
	// the same for the clip's start part, loop section and end part, each nil when it puts away no more than stowed.
	stowed     []bool
	partStowed [3][]bool
}

// Repeats reports whether the clip plays in a loop by default: a loop clip, or a seamless one.
func (c *CharacterMotionClip) Repeats() bool { return c.Loop || c.Seamless }

// PartFrames returns the half-open frame range of the clip's start, loop or end part containing frame.
func (c *CharacterMotionClip) PartFrames(frame int) [2]int {
	start, end := c.LoopStart, c.Frames
	if c.LoopEnd > start {
		end = min(c.LoopEnd, end)
	}
	switch {
	case frame < start:
		return [2]int{0, start}
	case frame >= end:
		return [2]int{end, c.Frames}
	default:
		return [2]int{start, end}
	}
}

// CharacterMotionMorph names a mesh whose shape keys a motion drives, and those keys in the order the clips give
// their weights.
type CharacterMotionMorph struct {
	Mesh    string
	Targets []string
}

// motionMorphChannel holds the weights of every key of Morphs[morph] for each frame, or for a single held frame.
// It also caches each key's bounds and the largest step that a seam carries (see motionCarryStep).
type motionMorphChannel struct {
	morph            int
	values           []float32
	low              []float32
	high             []float32
	limit            float32
	directionalPairs []motionMorphPair
	blink            *motionLoopBlink
}

type motionMorphPair struct {
	positive, negative int
}

func newMotionMorphChannel(morph, count int, values []float32) motionMorphChannel {
	low, high := slices.Clone(values[:count]), slices.Clone(values[:count])
	for frame := count; frame < len(values); frame += count {
		for k, w := range values[frame : frame+count] {
			low[k], high[k] = min(low[k], w), max(high[k], w)
		}
	}
	c := motionMorphChannel{morph: morph, values: values, low: low, high: high}
	if frames := len(values) / count; frames > 1 {
		steps := make([]float32, frames-1)
		for f := range steps {
			steps[f] = motionWeightStep(c.weights(f, count), c.weights(f+1, count))
		}
		c.limit = motionCarryStep * motionMovingMedian(steps)
	}
	return c
}

// weights returns the weights of the channel's count keys at frame, clamped to its frames.
func (c motionMorphChannel) weights(frame, count int) []float32 {
	return c.values[min(max(frame, 0), len(c.values)/count-1)*count:][:count]
}

// motionWeightStep is the largest change of any key from weights a to weights b.
func motionWeightStep(a, b []float32) float32 {
	var step float32
	for k := range a {
		step = max(step, abs32(b[k]-a[k]))
	}
	return step
}

type motionNode struct {
	parent int
	rest   motionTRS
	world  motionAffine
}

type motionTRS struct {
	t [3]float64
	r [4]float64
	s [3]float64
}

const (
	motionTranslation = iota
	motionRotation
	motionScale
)

// motionChannel holds one record per frame, or a single record for a value the clip holds still. limit is the
// largest step between two frames that a seam carries on past it (see motionCarryStep).
type motionChannel struct {
	node   int
	path   int
	values []float32
	limit  float64
}

// motionCarryStep is how many times both its median step between the frames it moves and the step before it a
// channel's step into a seam must be for the carry to hold its last pose rather than carry that motion on past the
// seam: a prop or helper jumping. A step only past the median is a channel that mostly holds still and moves there.
const motionCarryStep = 8.0

// motionHidden is the scale below which a clip hides a node: the hosted motions hide nodes at a scale of 0 or 0.001.
const motionHidden = 0.01

type motionCarryLimits struct {
	once   sync.Once
	limits []float64
}

func (l *motionCarryLimits) forChannels(channels []motionChannel) []float64 {
	l.once.Do(func() {
		l.limits = make([]float64, len(channels))
		for i, channel := range channels {
			l.limits[i] = motionChannelLimit(channel)
		}
	})
	return l.limits
}

func motionChannelLimit(c motionChannel) float64 {
	frames := c.frames()
	if frames <= 1 {
		return 0
	}
	steps := make([]float64, frames-1)
	for f := range steps {
		steps[f] = motionKeyStep(c.path, c.key(f), c.key(f+1))
	}
	return motionCarryStep * motionMovingMedian(steps)
}

func newMotionChannel(node, path int, values []float32) motionChannel {
	c := motionChannel{node: node, path: path, values: values}
	c.limit = motionChannelLimit(c)
	return c
}

// motionMovingMedian returns the median of the steps above zero, the frames a channel moves between, or 0 when it
// never moves. It sorts steps.
func motionMovingMedian[T float32 | float64](steps []T) T {
	steps = slices.DeleteFunc(steps, func(step T) bool { return step <= 0 || math.IsNaN(float64(step)) })
	if len(steps) == 0 {
		return 0
	}
	slices.Sort(steps)
	return steps[len(steps)/2]
}

func (c motionChannel) components() int {
	if c.path == motionRotation {
		return 4
	}
	return 3
}

func (c motionChannel) frames() int { return len(c.values) / c.components() }

// keys returns the channel's values from frame from up to frame to, clamped to its keys and holding at least one.
func (c motionChannel) keys(from, to int) []float32 {
	frames, components := c.frames(), c.components()
	from = min(max(from, 0), frames-1)
	to = min(max(to, from+1), frames)
	return c.values[from*components : to*components]
}

// key returns the channel's value at frame, clamped to its keys.
func (c motionChannel) key(frame int) []float32 {
	components := c.components()
	return c.values[min(max(frame, 0), c.frames()-1)*components:][:components]
}

// motionKeyStep is how far a channel of path moves from key a to key b: the distance for a translation or scale,
// the angle in radians for a rotation.
func motionKeyStep(path int, a, b []float32) float64 {
	if path == motionRotation {
		qa, okA := normalizeMotionQuaternion(a)
		qb, okB := normalizeMotionQuaternion(b)
		if !okA || !okB {
			return 0
		}
		// The vector part of the rotation between equal keys cancels to exactly 0, where acos of their dot product
		// does not.
		d := mulMotionQuaternion(conjugateMotionQuaternion(qa), qb)
		return 2 * math.Atan2(math.Sqrt(d[0]*d[0]+d[1]*d[1]+d[2]*d[2]), math.Abs(d[3]))
	}
	var sum float64
	for i := range 3 {
		d := float64(b[i]) - float64(a[i])
		sum += d * d
	}
	return math.Sqrt(sum)
}

// motionReference is a vertex of the source model in mod space with its skin and its four bone nodes and weights.
type motionReference struct {
	position [3]float32
	skin     int32
	nodes    [4]int32
	weights  [4]float32
}

// motionAffine is a 3x4 row-major affine matrix.
type motionAffine [12]float64

func motionIdentity() motionAffine {
	return motionAffine{1, 0, 0, 0, 0, 1, 0, 0, 0, 0, 1, 0}
}

func (a motionAffine) mul(b motionAffine) motionAffine {
	var out motionAffine
	for row := range 3 {
		for col := range 4 {
			value := a[row*4]*b[col] + a[row*4+1]*b[4+col] + a[row*4+2]*b[8+col]
			if col == 3 {
				value += a[row*4+3]
			}
			out[row*4+col] = value
		}
	}
	return out
}

func (a motionAffine) apply(p [3]float64) [3]float64 {
	return [3]float64{
		a[0]*p[0] + a[1]*p[1] + a[2]*p[2] + a[3],
		a[4]*p[0] + a[5]*p[1] + a[6]*p[2] + a[7],
		a[8]*p[0] + a[9]*p[1] + a[10]*p[2] + a[11],
	}
}

func (a motionAffine) inverse() (motionAffine, bool) {
	c00 := a[5]*a[10] - a[6]*a[9]
	c01 := a[6]*a[8] - a[4]*a[10]
	c02 := a[4]*a[9] - a[5]*a[8]
	det := a[0]*c00 + a[1]*c01 + a[2]*c02
	if det == 0 || math.IsNaN(det) || math.IsInf(det, 0) {
		return motionAffine{}, false
	}
	inv := 1 / det
	var out motionAffine
	out[0] = c00 * inv
	out[1] = (a[2]*a[9] - a[1]*a[10]) * inv
	out[2] = (a[1]*a[6] - a[2]*a[5]) * inv
	out[4] = c01 * inv
	out[5] = (a[0]*a[10] - a[2]*a[8]) * inv
	out[6] = (a[2]*a[4] - a[0]*a[6]) * inv
	out[8] = c02 * inv
	out[9] = (a[1]*a[8] - a[0]*a[9]) * inv
	out[10] = (a[0]*a[5] - a[1]*a[4]) * inv
	for row := range 3 {
		out[row*4+3] = -(out[row*4]*a[3] + out[row*4+1]*a[7] + out[row*4+2]*a[11])
	}
	return out, true
}

func (trs motionTRS) affine() motionAffine {
	x, y, z, w := trs.r[0], trs.r[1], trs.r[2], trs.r[3]
	s := trs.s
	return motionAffine{
		(1 - 2*(y*y+z*z)) * s[0], 2 * (x*y - z*w) * s[1], 2 * (x*z + y*w) * s[2], trs.t[0],
		2 * (x*y + z*w) * s[0], (1 - 2*(x*x+z*z)) * s[1], 2 * (y*z - x*w) * s[2], trs.t[1],
		2 * (x*z - y*w) * s[0], 2 * (y*z + x*w) * s[1], (1 - 2*(x*x+y*y)) * s[2], trs.t[2],
	}
}

// motionTRSFromMatrix splits a column-major glTF matrix with positive scale into its parts.
func motionTRSFromMatrix(m [16]float64) motionTRS {
	trs := motionTRS{t: [3]float64{m[12], m[13], m[14]}}
	var columns [3][3]float64
	for col := range 3 {
		length := math.Sqrt(m[col*4]*m[col*4] + m[col*4+1]*m[col*4+1] + m[col*4+2]*m[col*4+2])
		trs.s[col] = length
		if length == 0 {
			length = 1
		}
		for row := range 3 {
			columns[col][row] = m[col*4+row] / length
		}
	}
	r00, r11, r22 := columns[0][0], columns[1][1], columns[2][2]
	r10, r01 := columns[0][1], columns[1][0]
	r20, r02 := columns[0][2], columns[2][0]
	r21, r12 := columns[1][2], columns[2][1]
	switch trace := r00 + r11 + r22; {
	case trace > 0:
		s := math.Sqrt(trace+1) * 2
		trs.r = [4]float64{(r21 - r12) / s, (r02 - r20) / s, (r10 - r01) / s, s / 4}
	case r00 > r11 && r00 > r22:
		s := math.Sqrt(1+r00-r11-r22) * 2
		trs.r = [4]float64{s / 4, (r01 + r10) / s, (r02 + r20) / s, (r21 - r12) / s}
	case r11 > r22:
		s := math.Sqrt(1+r11-r00-r22) * 2
		trs.r = [4]float64{(r01 + r10) / s, s / 4, (r12 + r21) / s, (r02 - r20) / s}
	default:
		s := math.Sqrt(1+r22-r00-r11) * 2
		trs.r = [4]float64{(r02 + r20) / s, (r12 + r21) / s, s / 4, (r10 - r01) / s}
	}
	return trs
}

// parseCharacterMotion reads a gzip-compressed motion GLB written by scripts/import-character-motion.mjs.
func (t *Service) parseCharacterMotion(compressed []byte, game string) (*CharacterMotion, error) {
	glb, err := t.gunzipGLB(compressed, characterMotionMaxGLB, "character motion")
	if err != nil {
		return nil, err
	}
	doc, bin, err := splitCharacterGLB(glb)
	if err != nil {
		return nil, err
	}
	if doc.Extras.Format != 2 {
		return nil, fmt.Errorf("unsupported character motion format %d", doc.Extras.Format)
	}
	if doc.Extras.FPS <= 0 || doc.Extras.FPS > characterMotionMaxFPS {
		return nil, fmt.Errorf("invalid character motion frame rate %v", doc.Extras.FPS)
	}

	motion := &CharacterMotion{
		Game: strings.ToUpper(game), Character: doc.Extras.Character, FPS: doc.Extras.FPS,
		unit: modUnitsPerMetre(game),
	}
	if err := motion.readNodes(doc); err != nil {
		return nil, err
	}
	accessor := func(index, components int) ([]float32, error) {
		return readCharacterAccessor(doc, bin, index, components)
	}
	if err := motion.readSkins(doc, accessor); err != nil {
		return nil, err
	}
	if index := motionSkinIndexes[motion.Game]; index != nil {
		skins, err := index()
		if err != nil {
			return nil, err
		}
		if entry, ok := skins[motion.Character]; ok && fmt.Sprintf("%x", sha256.Sum256(compressed)) == entry.SHA256 {
			motion.drawReferences = make(map[MotionDraw]MotionReference)
			for i, palette := range entry.Palettes {
				for _, first := range palette.First {
					draw := MotionDraw{Hash: palette.Hash, FirstIndex: first}
					motion.drawReferences[draw] = MotionReference{palette: &entry.Palettes[i]}
				}
			}
		}
	}
	if err := motion.readClips(doc, accessor); err != nil {
		return nil, err
	}
	if err := motion.markStowed(); err != nil {
		return nil, err
	}
	if err := motion.fitLoops(); err != nil {
		return nil, err
	}
	motion.restoreLoopBlinks()
	if err := motion.markPartStowed(); err != nil {
		return nil, err
	}
	return motion, nil
}

func (t *Service) gunzipGLB(compressed []byte, limit int64, kind string) ([]byte, error) {
	reader, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		return nil, err
	}
	defer func() { _ = reader.Close() }()

	// The trailer stores the uncompressed size modulo 2^32. Bound speculative allocations.
	capacity := min(int64(len(compressed))*3, limit)
	size := int64(binary.LittleEndian.Uint32(compressed[len(compressed)-4:]))
	if size > int64(len(compressed)) && size <= min(int64(len(compressed))*16, limit) {
		capacity = size
	}
	// ReadFrom needs room for the final EOF read even when the trailer size is exact.
	storage := make([]byte, capacity+bytes.MinRead)
	// Leave optional headers, concatenated streams and error reporting to the Go reader.
	if compressed[3] == 0 && size > 0 && size <= capacity && t.nativeKernels().inflate(compressed, storage[:size]) {
		return storage[:size], nil
	}
	buf := bytes.NewBuffer(storage[:0])
	if _, err := io.Copy(buf, io.LimitReader(reader, limit+1)); err != nil {
		return nil, err
	}
	if int64(buf.Len()) > limit {
		return nil, fmt.Errorf("%s is too large", kind)
	}
	return buf.Bytes(), nil
}

// modUnitsPerMetre is how many mod-space units make a metre: WWMI mods keep Unreal's centimetres, the other games'
// mods use metres.
func modUnitsPerMetre(game string) float64 {
	if strings.EqualFold(game, "WWMI") {
		return 100
	}
	return 1
}

// fromMetres converts a length in metres to mod units.
func (m *CharacterMotion) fromMetres(length float64) float64 {
	if m.unit == 0 {
		return length
	}
	return length * m.unit
}

func (m *CharacterMotion) readNodes(doc *characterGLTF) error {
	m.nodes = make([]motionNode, len(doc.Nodes))
	m.names = make([]string, len(doc.Nodes))
	for i := range m.nodes {
		m.nodes[i].parent = -1
		m.names[i] = doc.Nodes[i].Name
	}
	for i, node := range doc.Nodes {
		rest := motionTRS{r: [4]float64{0, 0, 0, 1}, s: [3]float64{1, 1, 1}}
		if node.Matrix != nil {
			rest = motionTRSFromMatrix(*node.Matrix)
		}
		if node.Translation != nil {
			rest.t = *node.Translation
		}
		if node.Rotation != nil {
			rest.r = *node.Rotation
		}
		if node.Scale != nil {
			rest.s = *node.Scale
		}
		// The pose blends rotations as unit quaternions. affine() turns a zero one into no rotation, so it becomes
		// the identity.
		var ok bool
		if rest.r, ok = unitMotionQuaternion(rest.r); !ok {
			rest.r = [4]float64{0, 0, 0, 1}
		}
		m.nodes[i].rest = rest
		for _, child := range node.Children {
			if child < 0 || child >= len(m.nodes) || child == i || m.nodes[child].parent >= 0 {
				return fmt.Errorf("node %d has an invalid child %d", i, child)
			}
			m.nodes[child].parent = i
		}
	}
	order, err := m.buildNodeOrder()
	if err != nil {
		return err
	}
	m.nodeOrder = order
	rest := make([]motionTRS, len(m.nodes))
	for i := range m.nodes {
		rest[i] = m.nodes[i].rest
	}
	worlds, err := m.worlds(rest, nil)
	if err != nil {
		return err
	}
	for i := range m.nodes {
		m.nodes[i].world = worlds[i]
	}
	return nil
}

// buildNodeOrder returns node indices in topological order (parents before children) and rejects cycles.
func (m *CharacterMotion) buildNodeOrder() ([]int, error) {
	order := make([]int, 0, len(m.nodes))
	state := make([]uint8, len(m.nodes))
	var visit func(int, int) error
	visit = func(i, depth int) error {
		if state[i] == 2 {
			return nil
		}
		if state[i] == 1 || depth > len(m.nodes) {
			return errors.New("node hierarchy has a cycle")
		}
		state[i] = 1
		if parent := m.nodes[i].parent; parent >= 0 {
			if err := visit(parent, depth+1); err != nil {
				return err
			}
		}
		state[i] = 2
		order = append(order, i)
		return nil
	}
	for i := range m.nodes {
		if err := visit(i, 0); err != nil {
			return nil, err
		}
	}
	return order, nil
}

// worlds composes local transforms into world matrices, into out when it has room.
func (m *CharacterMotion) worlds(local []motionTRS, out []motionAffine) ([]motionAffine, error) {
	if len(out) != len(m.nodes) {
		out = make([]motionAffine, len(m.nodes))
	}
	order := m.nodeOrder
	if len(order) != len(m.nodes) {
		var err error
		if order, err = m.buildNodeOrder(); err != nil {
			return nil, err
		}
	}
	for _, i := range order {
		matrix := local[i].affine()
		if parent := m.nodes[i].parent; parent >= 0 {
			matrix = out[parent].mul(matrix)
		}
		out[i] = matrix
	}
	return out, nil
}

func (m *CharacterMotion) readSkins(doc *characterGLTF, accessor func(int, int) ([]float32, error)) error {
	binds, err := m.readSkinBinds(doc, accessor)
	if err != nil {
		return err
	}
	for _, node := range doc.Nodes {
		if node.Mesh == nil || node.Skin == nil || *node.Mesh < 0 || *node.Mesh >= len(doc.Meshes) ||
			*node.Skin < 0 || *node.Skin >= len(doc.Skins) {
			continue
		}
		skin := doc.Skins[*node.Skin]
		toMod := m.toMod.mul(binds[*node.Skin])
		for _, primitive := range doc.Meshes[*node.Mesh].Primitives {
			if err := m.readReference(primitive.Attributes, *node.Skin, skin.Joints, toMod, accessor); err != nil {
				return err
			}
		}
	}
	return nil
}

// readSkinBinds reads the skins' joints and binds the skeleton to mod space. It returns each skin's mesh-to-world
// bind.
func (m *CharacterMotion) readSkinBinds(
	doc *characterGLTF,
	accessor func(int, int) ([]float32, error),
) ([]motionAffine, error) {
	binds := make([]motionAffine, len(doc.Skins))
	for s, skin := range doc.Skins {
		if len(skin.Joints) == 0 || skin.InverseBindMatrices == nil {
			return nil, fmt.Errorf("skin %d has no joints", s)
		}
		values, err := accessor(*skin.InverseBindMatrices, 16)
		if err != nil {
			return nil, err
		}
		if len(values) != len(skin.Joints)*16 {
			return nil, fmt.Errorf("skin %d has %d bind matrices for %d joints", s, len(values)/16, len(skin.Joints))
		}
		for _, node := range skin.Joints {
			if node < 0 || node >= len(m.nodes) {
				return nil, fmt.Errorf("skin %d joint %d does not exist", s, node)
			}
		}
		// Every joint of a skin shares one mesh-to-world bind, its rest world times its inverse bind.
		binds[s] = m.nodes[skin.Joints[0]].world.mul(motionInverseBind(values))
		m.skins = append(m.skins, skin.Joints)
	}
	if len(binds) == 0 {
		return nil, errors.New("character motion has no skin")
	}
	if err := m.bindSkeleton(binds[0]); err != nil {
		return nil, err
	}
	return binds, nil
}

func motionInverseBind(values []float32) motionAffine {
	var bind motionAffine
	for row := range 3 {
		for col := range 4 {
			bind[row*4+col] = float64(values[col*4+row])
		}
	}
	return bind
}

// bindSkeleton sets the transforms between the skeleton's mesh space, where bind takes it to world space, and
// mod space.
func (m *CharacterMotion) bindSkeleton(bind motionAffine) error {
	bindInverse, ok := bind.inverse()
	if !ok {
		return errors.New("character motion bind is singular")
	}
	flip := motionIdentity()
	if m.Game == "GIMI" || m.Game == "SRMI" || m.Game == "ZZMI" || m.Game == "EFMI" {
		flip[0] = -1
	}
	m.toMod = flip.mul(bindInverse)
	m.fromMod = bind.mul(flip)
	m.restInv = make([]motionAffine, len(m.nodes))
	for i, node := range m.nodes {
		inverse, ok := node.world.inverse()
		if !ok {
			inverse = motionIdentity()
		}
		m.restInv[i] = inverse.mul(m.fromMod)
	}
	return nil
}

func (m *CharacterMotion) readReference(
	attributes map[string]int,
	skin int,
	joints []int,
	toMod motionAffine,
	accessor func(int, int) ([]float32, error),
) error {
	positionIndex, okPosition := attributes["POSITION"]
	jointIndex, okJoints := attributes["JOINTS_0"]
	weightIndex, okWeights := attributes["WEIGHTS_0"]
	if !okPosition || !okJoints || !okWeights {
		return nil
	}
	positions, err := accessor(positionIndex, 3)
	if err != nil {
		return err
	}
	jointValues, err := accessor(jointIndex, 4)
	if err != nil {
		return err
	}
	weights, err := accessor(weightIndex, 4)
	if err != nil {
		return err
	}
	count := len(positions) / 3
	if len(jointValues) != count*4 || len(weights) != count*4 {
		return errors.New("reference mesh attributes differ in length")
	}
	for v := range count {
		p := toMod.apply([3]float64{float64(positions[v*3]), float64(positions[v*3+1]), float64(positions[v*3+2])})
		ref := motionReference{position: [3]float32{float32(p[0]), float32(p[1]), float32(p[2])}, skin: int32(skin)}
		for k := range 4 {
			ref.nodes[k] = -1
			joint := int(jointValues[v*4+k])
			if weights[v*4+k] > 0 && joint >= 0 && joint < len(joints) {
				ref.nodes[k], ref.weights[k] = int32(joints[joint]), weights[v*4+k]
			}
		}
		m.refs = append(m.refs, ref)
	}
	return nil
}

func (m *CharacterMotion) readClips(doc *characterGLTF, accessor func(int, int) ([]float32, error)) error {
	for a, animation := range doc.Animations {
		clip := CharacterMotionClip{Name: animation.Name, Frames: 1}
		var loopFrom, loopTo *float64
		if a < len(doc.Extras.Clips) {
			info := doc.Extras.Clips[a]
			clip.Name, clip.Group, clip.Loop = info.Name, info.Group, info.Mode == "loop"
			loopFrom = info.LoopFrom
			for _, segment := range info.Segments {
				if clip.Loop && segment.Part == "loop" && segment.To > segment.From {
					loopFrom, loopTo = &segment.From, &segment.To
				}
			}
		}
		for _, channel := range animation.Channels {
			if channel.Sampler < 0 || channel.Sampler >= len(animation.Samplers) || channel.Target.Node < 0 ||
				channel.Target.Node >= len(m.nodes) {
				return fmt.Errorf("clip %s has an invalid channel", clip.Name)
			}
			path, components := motionTranslation, 3
			switch channel.Target.Path {
			case "rotation":
				path, components = motionRotation, 4
			case "scale":
				path = motionScale
			case "translation":
			case "weights":
				morph, err := m.readMorphChannel(doc, channel.Target.Node, animation.Samplers[channel.Sampler].Output,
					accessor)
				if err != nil {
					return fmt.Errorf("clip %s: %w", clip.Name, err)
				}
				if morph.values != nil {
					clip.Frames = max(clip.Frames, len(morph.values)/len(m.Morphs[morph.morph].Targets))
					clip.morphs = append(clip.morphs, morph)
				}
				continue
			default:
				continue
			}
			values, err := accessor(animation.Samplers[channel.Sampler].Output, components)
			if err != nil {
				return fmt.Errorf("clip %s: %w", clip.Name, err)
			}
			if len(values) == 0 {
				continue
			}
			clip.Frames = max(clip.Frames, len(values)/components)
			clip.channels = append(clip.channels, motionChannel{node: channel.Target.Node, path: path, values: values})
		}
		if len(clip.channels) > 0 {
			clip.carry = &motionCarryLimits{}
		}
		if loopFrom != nil && *loopFrom >= 0 {
			clip.Loop = true
			clip.LoopStart = min(int(math.Round(*loopFrom*m.FPS)), clip.Frames-1)
		}
		if loopTo != nil {
			if end := int(math.Round(*loopTo * m.FPS)); end > clip.LoopStart && end < clip.Frames {
				clip.LoopEnd = end
			}
		}
		clip.LoopEntry = clip.LoopStart
		m.Clips = append(m.Clips, clip)
	}
	return nil
}

// readMorphChannel reads a channel of shape key weights, adding the mesh its node names to Morphs.
func (m *CharacterMotion) readMorphChannel(
	doc *characterGLTF,
	node, output int,
	accessor func(int, int) ([]float32, error),
) (motionMorphChannel, error) {
	morph := doc.Nodes[node].Extras.Morph
	if morph == nil || morph.Mesh == "" || len(morph.Targets) == 0 || len(morph.Targets) > characterOriginalMaxTargets {
		return motionMorphChannel{}, fmt.Errorf("node %d drives shape keys it does not name", node)
	}
	index := slices.IndexFunc(m.Morphs, func(known CharacterMotionMorph) bool { return known.Mesh == morph.Mesh })
	if index < 0 {
		m.Morphs = append(m.Morphs, CharacterMotionMorph{Mesh: morph.Mesh, Targets: morph.Targets})
		index = len(m.Morphs) - 1
	} else if !slices.Equal(m.Morphs[index].Targets, morph.Targets) {
		// Another node names the mesh with other keys; its weights cannot be told apart, so they are left out.
		return motionMorphChannel{}, nil
	}
	values, err := accessor(output, 1)
	if err != nil {
		return motionMorphChannel{}, err
	}
	count := len(morph.Targets)
	if len(values)%count != 0 {
		return motionMorphChannel{}, fmt.Errorf("mesh %s weights do not fill whole frames", morph.Mesh)
	}
	if len(values) == 0 {
		return motionMorphChannel{}, nil
	}
	channel := newMotionMorphChannel(index, count, values)
	if m.Game == "ZZMI" {
		channel.directionalPairs = zzmiMouthMorphPairs(morph.Targets, values)
	}
	return channel, nil
}

func zzmiMouthMorphPairs(targets []string, values []float32) []motionMorphPair {
	const tolerance = 2.0 / 32767 // Two steps in the motion export's normalized int16 weights.
	var pairs []motionMorphPair
pairNames:
	for _, names := range [...][2]string{
		{"R_Up", "R_Down"}, {"L_Up", "L_Down"}, {"R_Out", "R_In"}, {"L_Out", "L_In"},
		{"Up", "Down"}, {"Right", "Left"},
	} {
		positive := slices.Index(targets, "Fac_Mth_"+names[0])
		negative := slices.Index(targets, "Fac_Mth_"+names[1])
		if positive < 0 || negative < 0 {
			continue
		}
		active := false
		for frame := range slices.Chunk(values, len(targets)) {
			a, b := frame[positive], frame[negative]
			if !(abs32(a+b) <= tolerance) {
				continue pairNames
			}
			active = active || max(abs32(a), abs32(b)) > tolerance
		}
		if active {
			pairs = append(pairs, motionMorphPair{positive: positive, negative: negative})
		}
	}
	return pairs
}

// MorphBounds returns the lowest and highest source weights of a key over the half-open frame range.
func (m *CharacterMotion) MorphBounds(clip, morph, key int, frames [2]int) (low, high float32) {
	channel := m.morphChannel(clip, morph, key)
	if channel == nil || frames[0] >= frames[1] {
		return 0, 0
	}
	count := len(channel.low)
	last := len(channel.values)/count - 1
	first := min(max(frames[0], 0), last)
	end := min(max(frames[1]-1, 0), last)
	if first == 0 && end == last {
		return channel.low[key], channel.high[key]
	}
	low, high = channel.values[first*count+key], channel.values[first*count+key]
	for frame := first + 1; frame <= end; frame++ {
		weight := channel.values[frame*count+key]
		low, high = min(low, weight), max(high, weight)
	}
	return low, high
}

// MorphWeight returns the source weight of a key at a frame, clamped to the channel's frames.
func (m *CharacterMotion) MorphWeight(clip, morph, key, frame int) float32 {
	channel := m.morphChannel(clip, morph, key)
	if channel == nil {
		return 0
	}
	return channel.weights(frame, len(channel.low))[key]
}

// HasRestoredBlink reports whether the key has a reconstructed blink in the given loop section.
func (m *CharacterMotion) HasRestoredBlink(clip, morph, key int, section [2]int) bool {
	channel := m.morphChannel(clip, morph, key)
	if channel == nil || channel.blink == nil {
		return false
	}
	blink := channel.blink
	return key == blink.keys.close && section == [2]int{blink.start, blink.start + len(blink.samples)}
}

func (m *CharacterMotion) morphChannel(clip, morph, key int) *motionMorphChannel {
	if clip < 0 || clip >= len(m.Clips) || key < 0 {
		return nil
	}
	channels := m.Clips[clip].morphs
	for i := range channels {
		channel := &channels[i]
		if channel.morph == morph && key < len(channel.low) {
			return channel
		}
	}
	return nil
}

// MorphWeights writes into weights[i], for each of Morphs the clip drives, the weights of its keys a fraction t of
// the way from frame to next, carrying the jumps at seams as EvaluateFrom does within each key's range over the
// clip, and reports in driven which morphs the clip drives. Both slices are indexed like Morphs, and weights[i] must
// hold one value per key.
func (m *CharacterMotion) MorphWeights(
	clip, frame, next int,
	t float64,
	seams []CharacterMotionSeam,
	weights [][]float32,
	driven []bool,
) error {
	if clip < 0 || clip >= len(m.Clips) {
		return fmt.Errorf("clip %d does not exist", clip)
	}
	if len(weights) != len(m.Morphs) || len(driven) != len(m.Morphs) {
		return errors.New("morph output does not match the motion")
	}
	clear(driven)
	t = min(max(t, 0), 1)
	if math.IsNaN(t) {
		t = 0
	}
	current := &m.Clips[clip]
	var restored *motionMorphChannel
	for i := range current.morphs {
		channel := &current.morphs[i]
		count := len(m.Morphs[channel.morph].Targets)
		out := weights[channel.morph]
		if len(out) != count {
			return errors.New("morph output does not match the motion")
		}
		from, to := channel.weights(frame, count), channel.weights(next, count)
		for k := range out {
			out[k] = from[k] + (to[k]-from[k])*float32(t)
		}
		carried := false
		for _, seam := range seams {
			carry := float32(min(max(seam.Weight, 0), 1))
			if carry <= 0 || math.IsNaN(float64(carry)) {
				continue
			}
			before := channel.weights(seam.Last-1, count)
			last, entry := channel.weights(seam.Last, count), channel.weights(seam.Entry, count)
			if step := motionWeightStep(before, last); step > channel.limit &&
				step > motionCarryStep*motionWeightStep(channel.weights(seam.Last-2, count), before) {
				before = last
			}
			for k := range out {
				out[k] += (2*last[k] - before[k] - entry[k]) * carry
			}
			carried = true
		}
		if carried {
			for k := range out {
				out[k] = min(max(out[k], channel.low[k]), channel.high[k])
			}
		}
		// These pairs encode one signed axis. Splitting it earlier would blend two directions through zero.
		for _, pair := range channel.directionalPairs {
			direction := out[pair.positive]*0.5 - out[pair.negative]*0.5
			out[pair.positive], out[pair.negative] = max(direction, 0), max(-direction, 0)
		}
		if channel.blink != nil {
			restored = channel
		}
		driven[channel.morph] = true
	}
	if restored != nil {
		m.applyLoopBlink(current, restored, frame, next, t, seams, weights)
	}
	return nil
}

// CharacterMotionPose evaluates frames of a motion. It reuses its buffers, so each goroutine needs its own.
type CharacterMotionPose struct {
	props  *CharacterMotionPose
	motion *CharacterMotion
	local  []motionTRS
	world  []motionAffine
	// held is the local pose Hold kept, and evaluated reports that local holds an evaluated pose.
	held      []motionTRS
	evaluated bool
	// uncarried is the local pose before seams are carried, and popped marks the nodes that show a seam's jump as the
	// clip does.
	uncarried []motionTRS
	popped    []bool
}

func (m *CharacterMotion) NewPose() *CharacterMotionPose {
	return &CharacterMotionPose{
		motion: m, local: make([]motionTRS, len(m.nodes)), world: make([]motionAffine, len(m.nodes)),
		held: make([]motionTRS, len(m.nodes)), uncarried: make([]motionTRS, len(m.nodes)),
		popped: make([]bool, len(m.nodes)),
	}
}

// Hold keeps the pose last evaluated, blend included, for EvaluateFrom to fade from. It reports false before the
// first evaluation.
func (p *CharacterMotionPose) Hold() bool {
	if !p.evaluated {
		return false
	}
	copy(p.held, p.local)
	if p.props != nil {
		p.props.Hold()
	}
	return true
}

// Evaluate writes into out, for every node, the 3x4 row-major matrix that moves a mod vertex bound to that node
// from the rest pose to frame of clip.
func (p *CharacterMotionPose) Evaluate(clip, frame int, out [][12]float32) error {
	return p.EvaluateBetween(clip, frame, frame, 0, out)
}

// EvaluateBetween is Evaluate for the pose a fraction t of the way from frame to next: translations and scales
// are interpolated linearly and rotations along the shorter arc.
func (p *CharacterMotionPose) EvaluateBetween(clip, frame, next int, t float64, out [][12]float32) error {
	return p.EvaluateFrom(0, nil, clip, frame, next, t, out)
}

// CharacterMotionSeam is a step playback takes from frame Last of a clip to frame Entry, such as from the end of a
// part into the start of a loop section, where the clip's keys need not continue.
type CharacterMotionSeam struct {
	Last, Entry int
	// Weight is the share, from 0 to 1, of the jump at the seam that the pose carries: the difference between the
	// pose Last leads to, moving on as it moved into Last, and the pose at Entry.
	Weight float64
}

// EvaluateFrom is EvaluateBetween with the jump at each of seams carried by its weight, and then the pose Hold kept
// mixed in by the share hold, from 0 for none to 1 for the held pose alone, node by node in the same way frames are
// interpolated. A node that hides or shows, or is put away or brought back, at a seam (see seamPops) shows that
// seam's jump as the clip does, and a carried scale keeps its sign.
func (p *CharacterMotionPose) EvaluateFrom(
	hold float64,
	seams []CharacterMotionSeam,
	clip, frame, next int,
	t float64,
	out [][12]float32,
) error {
	m := p.motion
	if clip < 0 || clip >= len(m.Clips) {
		return fmt.Errorf("clip %d does not exist", clip)
	}
	if len(out) != len(m.nodes) && len(out) != m.BoneCount() {
		return errors.New("pose output does not match the skeleton")
	}
	if err := p.sample(hold, seams, clip, frame, next, t); err != nil {
		return err
	}
	for i := range m.nodes {
		matrix := m.toMod.mul(p.world[i]).mul(m.restInv[i])
		for k, value := range matrix {
			out[i][k] = float32(value)
		}
	}
	if len(out) > len(m.nodes) {
		return p.evaluateProps(hold, seams, clip, frame, next, t, out[len(m.nodes):])
	}
	return nil
}

func (p *CharacterMotionPose) sample(
	hold float64,
	seams []CharacterMotionSeam,
	clip, frame, next int,
	t float64,
) error {
	m := p.motion
	t = min(max(t, 0), 1)
	if math.IsNaN(t) {
		t = 0
	}
	for i := range m.nodes {
		p.local[i] = m.nodes[i].rest
	}
	channels := m.Clips[clip].channels
	for _, channel := range channels {
		from, to := channel.key(frame), channel.key(next)
		local := &p.local[channel.node]
		switch channel.path {
		case motionTranslation:
			local.t = lerpMotionVec3(from, to, t)
		case motionScale:
			local.s = lerpMotionVec3(from, to, t)
		case motionRotation:
			if q, ok := slerpMotionRotation(from, to, t); ok {
				local.r = q
			}
		}
	}
	copied := false
	var limits []float64
	for _, seam := range seams {
		carry := min(max(seam.Weight, 0), 1)
		if carry <= 0 || math.IsNaN(carry) {
			continue
		}
		if !copied {
			copy(p.uncarried, p.local)
			copied = true
			if carryLimits := m.Clips[clip].carry; carryLimits != nil {
				limits = carryLimits.forChannels(channels)
			}
		}
		clear(p.popped)
		for _, channel := range channels {
			if m.seamPops(channel, seam) {
				p.popped[channel.node] = true
			}
		}
		for idx, channel := range channels {
			if !p.popped[channel.node] {
				limit := channel.limit
				if idx < len(limits) {
					limit = limits[idx]
				}
				carrySeam(&p.local[channel.node], channel, limit, seam, carry)
			}
		}
	}
	if copied {
		for i := range p.local {
			for k, value := range p.uncarried[i].s {
				if value >= 0 {
					p.local[i].s[k] = max(p.local[i].s[k], 0)
				} else {
					p.local[i].s[k] = min(p.local[i].s[k], 0)
				}
			}
		}
	}
	if hold = min(max(hold, 0), 1); hold > 0 {
		for i := range p.local {
			local, held := &p.local[i], &p.held[i]
			for k := range 3 {
				local.t[k] += (held.t[k] - local.t[k]) * hold
				local.s[k] += (held.s[k] - local.s[k]) * hold
			}
			local.r = slerpMotionQuaternion(local.r, held.r, hold)
		}
	}
	p.evaluated = true
	worlds, err := m.worlds(p.local, p.world)
	if err != nil {
		return err
	}
	p.world = worlds
	return nil
}

// seamPops reports whether channel shows its node as the clip does at seam rather than carried across it: a scale
// that hides or shows the node there (see motionHidden), or that puts it away or brings it back (see StowedNodes),
// or a translation that puts it away or brings it back from motionStowClearance or further.
func (m *CharacterMotion) seamPops(channel motionChannel, seam CharacterMotionSeam) bool {
	last, entry := channel.key(seam.Last), channel.key(seam.Entry)
	switch channel.path {
	case motionScale:
		if motionScaleKeyStowed(last) != motionScaleKeyStowed(entry) {
			return true
		}
		for i := range 3 {
			if (abs32(last[i]) < motionHidden) != (abs32(entry[i]) < motionHidden) {
				return true
			}
		}
	case motionTranslation:
		return m.translationKeyStowed(channel.node, last) != m.translationKeyStowed(channel.node, entry) &&
			m.translationOffset(channel.node, last, entry) >= m.fromMetres(motionStowClearance)
	}
	return false
}

// carrySeam adds to local the share carry of the jump channel makes at seam. A step into the seam that jumps (see
// motionCarryStep) is not carried on.
func carrySeam(local *motionTRS, channel motionChannel, limit float64, seam CharacterMotionSeam, carry float64) {
	before, last, entry := channel.key(seam.Last-1), channel.key(seam.Last), channel.key(seam.Entry)
	if step := motionKeyStep(channel.path, before, last); step > limit &&
		step > motionCarryStep*motionKeyStep(channel.path, channel.key(seam.Last-2), before) {
		before = last
	}
	if channel.path != motionRotation {
		target := &local.t
		if channel.path == motionScale {
			target = &local.s
		}
		for i := range target {
			target[i] += (2*float64(last[i]) - float64(before[i]) - float64(entry[i])) * carry
		}
		return
	}

	b, okB := normalizeMotionQuaternion(before)
	l, okL := normalizeMotionQuaternion(last)
	e, okE := normalizeMotionQuaternion(entry)
	if !okB || !okL || !okE {
		return
	}
	continued := mulMotionQuaternion(mulMotionQuaternion(l, conjugateMotionQuaternion(b)), l)
	jump := mulMotionQuaternion(continued, conjugateMotionQuaternion(e))
	local.r = mulMotionQuaternion(slerpMotionQuaternion([4]float64{0, 0, 0, 1}, jump, carry), local.r)
}

// mulMotionQuaternion returns the rotation b followed by a, for quaternions stored x, y, z, w.
func mulMotionQuaternion(a, b [4]float64) [4]float64 {
	return [4]float64{
		a[3]*b[0] + a[0]*b[3] + a[1]*b[2] - a[2]*b[1],
		a[3]*b[1] - a[0]*b[2] + a[1]*b[3] + a[2]*b[0],
		a[3]*b[2] + a[0]*b[1] - a[1]*b[0] + a[2]*b[3],
		a[3]*b[3] - a[0]*b[0] - a[1]*b[1] - a[2]*b[2],
	}
}

func conjugateMotionQuaternion(q [4]float64) [4]float64 {
	return [4]float64{-q[0], -q[1], -q[2], q[3]}
}

func lerpMotionVec3(from, to []float32, t float64) [3]float64 {
	var out [3]float64
	for i := range out {
		out[i] = float64(from[i]) + (float64(to[i])-float64(from[i]))*t
	}
	return out
}

// slerpMotionRotation interpolates two quaternions along the shorter arc. A key with no length is left out, and
// false reports that no key gives the rotation.
func slerpMotionRotation(from, to []float32, t float64) ([4]float64, bool) {
	if t == 0 {
		return normalizeMotionQuaternion(from)
	}
	if t == 1 {
		return normalizeMotionQuaternion(to)
	}
	a, okA := normalizeMotionQuaternion(from)
	b, okB := normalizeMotionQuaternion(to)
	if !okA {
		return b, okB
	}
	if !okB {
		return a, true
	}
	return slerpMotionQuaternion(a, b, t), true
}

// slerpMotionQuaternion interpolates two unit quaternions along the shorter arc.
func slerpMotionQuaternion(a, b [4]float64, t float64) [4]float64 {
	cos := a[0]*b[0] + a[1]*b[1] + a[2]*b[2] + a[3]*b[3]
	if cos < 0 {
		cos = -cos
		b = [4]float64{-b[0], -b[1], -b[2], -b[3]}
	}
	wa, wb := 1-t, t
	// Nearly equal rotations divide by a vanishing sine, where the linear blend is as close.
	if cos < 0.9995 {
		angle := math.Acos(cos)
		sin := math.Sin(angle)
		wa, wb = math.Sin((1-t)*angle)/sin, math.Sin(t*angle)/sin
	}
	q := [4]float64{wa*a[0] + wb*b[0], wa*a[1] + wb*b[1], wa*a[2] + wb*b[2], wa*a[3] + wb*b[3]}
	length := math.Sqrt(q[0]*q[0] + q[1]*q[1] + q[2]*q[2] + q[3]*q[3])
	return [4]float64{q[0] / length, q[1] / length, q[2] / length, q[3] / length}
}

func normalizeMotionQuaternion(value []float32) ([4]float64, bool) {
	return unitMotionQuaternion([4]float64{float64(value[0]), float64(value[1]), float64(value[2]), float64(value[3])})
}

func unitMotionQuaternion(q [4]float64) ([4]float64, bool) {
	length := math.Sqrt(q[0]*q[0] + q[1]*q[1] + q[2]*q[2] + q[3]*q[3])
	if length == 0 || math.IsNaN(length) || math.IsInf(length, 0) {
		return q, false
	}
	return [4]float64{q[0] / length, q[1] / length, q[2] / length, q[3] / length}, true
}

// NodeCount is the length of the output Evaluate writes.
func (m *CharacterMotion) NodeCount() int { return len(m.nodes) }

// NodeName is the name of node i in the skeleton, or "" for one without.
func (m *CharacterMotion) NodeName(i int) string {
	if i < 0 || i >= len(m.names) {
		return ""
	}
	return m.names[i]
}

// NodeParent is the parent of node i in the skeleton, or -1 for a root.
func (m *CharacterMotion) NodeParent(i int) int { return m.nodes[i].parent }
