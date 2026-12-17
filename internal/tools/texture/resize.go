package texture

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/myparsleycat/ddsutil"
	"github.com/samber/lo"

	"nahida.live/desktop/internal/infra"
	"nahida.live/desktop/internal/modname"
)

const (
	textureProcessTimeout = 10 * time.Minute
)

type TextureResizeRunInput struct {
	TargetPath string                `json:"targetPath"`
	Settings   TextureResizeSettings `json:"settings"`
}

type TextureResizeModInput struct {
	Settings TextureResizeSettings `json:"settings"`
}

type TextureResizeFileRunInput struct {
	FilePath string                `json:"filePath"`
	Settings TextureResizeSettings `json:"settings"`
}

type TextureResizeFileResult struct {
	FilePath       string  `json:"filePath"`
	Status         string  `json:"status"`
	OriginalWidth  int     `json:"originalWidth"`
	OriginalHeight int     `json:"originalHeight"`
	OutputWidth    int     `json:"outputWidth"`
	OutputHeight   int     `json:"outputHeight"`
	OriginalFormat string  `json:"originalFormat"`
	OutputFormat   string  `json:"outputFormat"`
	BackupCreated  bool    `json:"backupCreated"`
	Message        *string `json:"message,omitempty"`
}

type TextureResizeResult struct {
	TargetPath string                    `json:"targetPath"`
	Processed  int                       `json:"processed"`
	Updated    int                       `json:"updated"`
	Skipped    int                       `json:"skipped"`
	Failed     int                       `json:"failed"`
	Files      []TextureResizeFileResult `json:"files"`
}

type TextureResizeProgressEvent struct {
	Status         string  `json:"status"`
	Operation      *string `json:"operation,omitempty"`
	FilePath       *string `json:"filePath,omitempty"`
	FileName       *string `json:"fileName,omitempty"`
	TotalFiles     *int    `json:"totalFiles,omitempty"`
	ProcessedFiles *int    `json:"processedFiles,omitempty"`
	Error          *string `json:"error,omitempty"`
}

type TextureUpscaleProgressEvent struct {
	Phase    string   `json:"phase"`
	Percent  *float64 `json:"percent"`
	Message  *string  `json:"message,omitempty"`
	FilePath *string  `json:"filePath,omitempty"`
}

type textureDecodedMetadata struct {
	Width, Height, Layers, Mipmaps int
	Format                         string
}

type textureEncodedMetadata struct {
	Path          string `json:"path"`
	Width         int    `json:"width"`
	Height        int    `json:"height"`
	OutputFormat  string `json:"outputFormat"`
	BackupCreated bool   `json:"backupCreated"`
}

func (t *Service) GetTextureResizeState() TextureResizeProgressEvent {
	t.textureMu.Lock()
	defer t.textureMu.Unlock()
	return t.textureState
}

func (t *Service) ResizeTextureFolder(ctx context.Context, input TextureResizeRunInput) (TextureResizeResult, error) {
	return t.resizeTextureFolder(ctx, input, filepath.Base)
}

// displayName names the folder in the progress shown to the user.
func (t *Service) resizeTextureFolder(
	ctx context.Context,
	input TextureResizeRunInput,
	displayName func(path string) string,
) (TextureResizeResult, error) {
	target := strings.TrimSpace(input.TargetPath)
	if target == "" {
		return TextureResizeResult{}, infra.ContractError("Target path is required.")
	}
	settings, err := t.saveFullTextureResizeSettings(ctx, input.Settings)
	if err != nil {
		return TextureResizeResult{}, err
	}
	if isTextureUpscaleOperation(settings.Operation) {
		return TextureResizeResult{}, infra.ContractError("Folder upscale is not supported.")
	}
	resolved, err := filepath.Abs(target)
	if err != nil {
		return TextureResizeResult{}, err
	}
	return t.runTextureResizeJob(
		ctx,
		resolved,
		displayName(resolved),
		settings,
		false,
		func(jobCtx context.Context) (TextureResizeResult, error) {
			return t.runTextureResize(jobCtx, resolved, settings)
		},
	)
}

func (t *Service) ResizeTextureMod(
	ctx context.Context,
	modPath string,
	input TextureResizeModInput,
) (TextureResizeResult, error) {
	return t.resizeTextureFolder(
		ctx,
		TextureResizeRunInput{TargetPath: modPath, Settings: input.Settings},
		modname.DisplayName,
	)
}

func (t *Service) ResizeTextureFile(ctx context.Context, input TextureResizeFileRunInput) (TextureResizeResult, error) {
	filePath := strings.TrimSpace(input.FilePath)
	if filePath == "" {
		return TextureResizeResult{}, infra.ContractError("File path is required.")
	}
	settings, err := t.saveFullTextureResizeSettings(ctx, input.Settings)
	if err != nil {
		return TextureResizeResult{}, err
	}
	resolved, err := filepath.Abs(filePath)
	if err != nil {
		return TextureResizeResult{}, err
	}
	return t.runTextureResizeJob(
		ctx,
		resolved,
		filepath.Base(resolved),
		settings,
		true,
		func(jobCtx context.Context) (TextureResizeResult, error) {
			if isTextureUpscaleOperation(settings.Operation) {
				return t.upscaleTextureFile(jobCtx, resolved, settings)
			}
			return t.runTextureResize(jobCtx, resolved, settings)
		},
	)
}

func (t *Service) saveFullTextureResizeSettings(
	ctx context.Context,
	settings TextureResizeSettings,
) (TextureResizeSettings, error) {
	return t.SaveTextureResizeSettings(ctx, TextureResizeSettingsPatch{
		Mode: &settings.Mode, Operation: &settings.Operation, Percent: &settings.Percent,
		CustomWidth: &settings.CustomWidth, CustomHeight: &settings.CustomHeight,
		OutputFormat: &settings.OutputFormat, Backup: &settings.Backup,
		UpscaleScale: &settings.UpscaleScale, UpscaleModel: &settings.UpscaleModel,
	})
}

func (t *Service) runTextureResizeJob(
	ctx context.Context,
	path string,
	name string,
	settings TextureResizeSettings,
	singleFile bool,
	work func(context.Context) (TextureResizeResult, error),
) (TextureResizeResult, error) {
	running := TextureResizeProgressEvent{
		Status: "running", Operation: lo.ToPtr(settings.Operation), FilePath: lo.ToPtr(path),
		FileName: lo.ToPtr(name),
	}
	if singleFile {
		running.TotalFiles, running.ProcessedFiles = lo.ToPtr(1), lo.ToPtr(0)
	}
	jobID := t.beginTextureJob(running)
	result, err := work(ctx)
	if infra.IsCancellationError(err) {
		cancelled := running
		cancelled.Status = "cancelled"
		cancelled.ProcessedFiles = lo.ToPtr(result.Processed)
		t.settleTextureJob(jobID, cancelled)
		return result, err
	}
	if err != nil {
		failed := running
		failed.Status, failed.Error = "failed", lo.ToPtr(err.Error())
		t.settleTextureJob(jobID, failed)
		return TextureResizeResult{}, infra.ReportError(t.log, err, "Tools", infra.Diagnostic{
			Severity: infra.DiagnosticError, Operation: "texture-resize", Stage: "execute",
			Fields: map[string]any{"path": path, "mode": settings.Operation, "singleFile": singleFile},
		})
	}
	completed := running
	completed.Status = "completed"
	completed.TotalFiles, completed.ProcessedFiles = lo.ToPtr(result.Processed), lo.ToPtr(result.Processed)
	t.settleTextureJob(jobID, completed)
	return result, nil
}

func (t *Service) beginTextureJob(running TextureResizeProgressEvent) uint64 {
	t.textureEventMu.Lock()
	defer t.textureEventMu.Unlock()
	t.textureMu.Lock()
	t.textureNextJob++
	jobID := t.textureNextJob
	t.textureJobs[jobID] = running
	t.textureState = running
	t.textureMu.Unlock()
	t.emitEvent("tools:textureResizeProgress", running)
	return jobID
}

func (t *Service) settleTextureJob(jobID uint64, terminal TextureResizeProgressEvent) {
	t.textureEventMu.Lock()
	defer t.textureEventMu.Unlock()
	t.textureMu.Lock()
	delete(t.textureJobs, jobID)
	var remaining *TextureResizeProgressEvent
	var highest uint64
	for id, state := range t.textureJobs {
		if remaining == nil || id > highest {
			copy := state
			remaining, highest = &copy, id
		}
	}
	toEmit := terminal
	if remaining != nil {
		toEmit = *remaining
	}
	t.textureState = toEmit
	idleAfterEmit := len(t.textureJobs) == 0
	t.textureMu.Unlock()
	t.emitEvent("tools:textureResizeProgress", toEmit)
	if idleAfterEmit {
		t.textureMu.Lock()
		t.textureState = TextureResizeProgressEvent{Status: "idle"}
		t.textureMu.Unlock()
	}
}

func (t *Service) runTextureResize(
	ctx context.Context,
	target string,
	settings TextureResizeSettings,
) (TextureResizeResult, error) {
	return executeTextureResize(ctx, t.log, textureResizeRequest{
		TargetPath: target, Mode: settings.Mode, Operation: settings.Operation,
		Percent: settings.Percent, CustomWidth: settings.CustomWidth, CustomHeight: settings.CustomHeight,
		OutputFormat: settings.OutputFormat, Backup: settings.Backup,
		encodeBlocks: t.nativeEncoder(ctx),
		loadNative:   t.loadNative,
	})
}

func (t *Service) upscaleTextureFile(
	ctx context.Context,
	path string,
	settings TextureResizeSettings,
) (TextureResizeResult, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return TextureResizeResult{}, err
	}
	metadata, err := parseDDS(raw)
	if err != nil {
		return TextureResizeResult{}, err
	}
	if reason := textureUpscaleSkipReason(metadata, settings.UpscaleScale); reason != nil {
		t.emitTextureUpscaleProgress("done", lo.ToPtr[float64](100), reason, path)
		return skippedTextureResizeResult(path, metadata, *reason), nil
	}
	source, err := ddsutil.Parse(raw)
	if err != nil {
		return TextureResizeResult{}, textureError("Failed to read DDS file '%s': %s", path, err)
	}
	// A cancellation is reported to the caller but not shown as an upscale error.
	fail := func(err error) (TextureResizeResult, error) {
		if !infra.IsCancellationError(err) {
			t.emitTextureUpscaleProgress("error", nil, lo.ToPtr(err.Error()), path)
		}
		return TextureResizeResult{}, err
	}
	engine := textureUpscaleEngine(settings.UpscaleModel)
	displayName := map[string]string{"realesrgan": "Real-ESRGAN", "realcugan": "Real-CUGAN"}[engine]
	t.emitTextureUpscaleProgress(
		"download",
		lo.ToPtr[float64](0),
		lo.ToPtr("Preparing "+displayName+" runtime"),
		path,
	)
	runtimeStatus, err := t.installTextureUpscaleRuntime(ctx, engine, func(phase string, percent *float64) {
		verb := "Downloading "
		if phase == "extract" {
			verb = "Extracting "
		}
		t.emitTextureUpscaleProgress(phase, percent, lo.ToPtr(verb+displayName+" runtime"), path)
	})
	if err != nil {
		return fail(err)
	}
	if runtimeStatus.BinaryPath == nil || runtimeStatus.ModelsPath == nil {
		return TextureResizeResult{}, fmt.Errorf("%s runtime is not installed", displayName)
	}
	workDir, err := os.MkdirTemp("", "nhd-texture-upscale-")
	if err != nil {
		return TextureResizeResult{}, err
	}
	defer func() { t.reportCleanup(os.RemoveAll(workDir), "upscaleTextureFile") }()
	inputPNG, outputPNG := filepath.Join(workDir, "input.png"), filepath.Join(workDir, "output.png")
	t.emitTextureUpscaleProgress("decode", nil, lo.ToPtr("Decoding DDS texture"), path)
	decoded, err := decodeDDSToPng(path, inputPNG)
	if err != nil {
		return fail(err)
	}
	if decoded.Layers > 1 {
		message := "Cubemap and layered DDS textures cannot be upscaled."
		t.emitTextureUpscaleProgress("done", lo.ToPtr[float64](100), lo.ToPtr(message), path)
		return skippedTextureResizeResult(path, metadata, message), nil
	}
	outputFormat := resolveTextureUpscaleOutputFormat(settings, decoded.Format, metadata.colorSpace)
	if outputFormat == "" {
		message := "This DDS format cannot be re-encoded after upscaling."
		t.emitTextureUpscaleProgress("done", lo.ToPtr[float64](100), lo.ToPtr(message), path)
		return skippedTextureResizeResult(path, metadata, message), nil
	}
	t.emitTextureUpscaleProgress("upscale", nil, lo.ToPtr("Running "+displayName), path)
	if err := t.runNCNNUpscaler(
		ctx,
		engine,
		*runtimeStatus.BinaryPath,
		*runtimeStatus.ModelsPath,
		inputPNG,
		outputPNG,
		settings,
	); err != nil {
		return fail(err)
	}
	if err := ctx.Err(); err != nil {
		return TextureResizeResult{}, err
	}
	t.emitTextureUpscaleProgress("encode", nil, lo.ToPtr("Encoding DDS texture"), path)
	encoded, err := encodePNGToDDS(ctx, outputPNG, path, outputFormat, source, settings.Backup,
		decoded.Mipmaps > 1, t.nativeEncoder(ctx))
	if err != nil {
		return fail(err)
	}
	expectedWidth := decoded.Width * settings.UpscaleScale
	expectedHeight := decoded.Height * settings.UpscaleScale
	if encoded.Width != expectedWidth || encoded.Height != expectedHeight {
		t.log.Warn(
			fmt.Sprintf(
				"%s output size %dx%d did not match expected %dx%d",
				displayName,
				encoded.Width,
				encoded.Height,
				expectedWidth,
				expectedHeight,
			),
			"TextureResizer:upscale",
		)
	}
	t.emitTextureUpscaleProgress("done", lo.ToPtr[float64](100), lo.ToPtr("Texture upscale completed"), path)
	return TextureResizeResult{
		TargetPath: path, Processed: 1, Updated: 1, Files: []TextureResizeFileResult{{
			FilePath: path, Status: "updated", OriginalWidth: decoded.Width, OriginalHeight: decoded.Height,
			OutputWidth: encoded.Width, OutputHeight: encoded.Height, OriginalFormat: decoded.Format,
			OutputFormat: encoded.OutputFormat, BackupCreated: encoded.BackupCreated,
		}},
	}, nil
}

func (t *Service) runNCNNUpscaler(
	parent context.Context,
	engine, binaryPath, modelsPath, inputPath, outputPath string,
	settings TextureResizeSettings,
) error {
	ctx, cancel := context.WithTimeout(parent, textureProcessTimeout)
	defer cancel()
	args := buildNCNNUpscalerArgs(engine, modelsPath, inputPath, outputPath, settings)
	command := exec.CommandContext(ctx, binaryPath, args...)
	command.Dir = filepath.Dir(binaryPath)
	configureTextureCommand(command)
	var stdout, stderr limitedTextureBuffer
	stdout.limit, stderr.limit = 1<<20, 1<<20
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		if parentErr := parent.Err(); parentErr != nil {
			return parentErr
		}
		displayName := textureUpscaleDisplayName(engine)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return errors.New(formatTextureProcessTimeout(displayName, strings.TrimSpace(stderr.String())))
		}
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			return errors.New(
				formatTextureProcessExit(displayName, exitErr.ExitCode(), strings.TrimSpace(stderr.String())),
			)
		}
		return err
	}
	if message := strings.TrimSpace(stdout.String()); message != "" {
		t.log.Info(message, "TextureResizer:upscale")
	}
	if !regularFile(outputPath) {
		return fmt.Errorf("%s did not create an output image", engine)
	}
	return nil
}

func textureUpscaleDisplayName(engine string) string {
	if engine == "realcugan" {
		return "Real-CUGAN"
	}
	return "Real-ESRGAN"
}

func formatTextureProcessTimeout(displayName, stderr string) string {
	return fmt.Sprintf(
		"%s timed out after %dms%s",
		displayName,
		textureProcessTimeout.Milliseconds(),
		textureProcessErrorSuffix(stderr),
	)
}

func formatTextureProcessExit(displayName string, code int, stderr string) string {
	return fmt.Sprintf("%s exited with code %d%s", displayName, code, textureProcessErrorSuffix(stderr))
}

func textureProcessErrorSuffix(stderr string) string {
	if stderr = strings.TrimSpace(stderr); stderr != "" {
		return ": " + stderr
	}
	return ""
}

func buildNCNNUpscalerArgs(engine, modelsPath, inputPath, outputPath string, settings TextureResizeSettings) []string {
	if engine == "realcugan" {
		modelDir := "models-" + strings.TrimPrefix(settings.UpscaleModel, "realcugan-")
		return []string{
			"-i",
			inputPath,
			"-o",
			outputPath,
			"-n",
			"0",
			"-s",
			strconv.Itoa(settings.UpscaleScale),
			"-t",
			"0",
			"-c",
			"3",
			"-f",
			"png",
			"-m",
			filepath.Join(modelsPath, modelDir),
		}
	}
	return []string{
		"-i",
		inputPath,
		"-o",
		outputPath,
		"-n",
		settings.UpscaleModel,
		"-s",
		strconv.Itoa(settings.UpscaleScale),
		"-t",
		"0",
		"-f",
		"png",
		"-m",
		modelsPath,
	}
}

func (t *Service) emitTextureUpscaleProgress(phase string, percent *float64, message *string, path string) {
	event := TextureUpscaleProgressEvent{
		Phase:    phase,
		Percent:  percent,
		Message:  message,
		FilePath: lo.ToPtr(path),
	}
	t.emitEvent("tools:textureUpscaleProgress", event)
}

func textureUpscaleEngine(model string) string {
	if strings.HasPrefix(model, "realcugan-") {
		return "realcugan"
	}
	return "realesrgan"
}

func isTextureUpscaleOperation(operation string) bool {
	return operation == "upscale" || operation == "upscale_and_convert"
}

func resolveTextureUpscaleOutputFormat(settings TextureResizeSettings, decodedFormat, colorSpace string) string {
	available := availableFormats(colorSpace)
	if settings.Operation == "upscale_and_convert" && contains(available, settings.OutputFormat) {
		return settings.OutputFormat
	}
	if contains(available, decodedFormat) {
		return decodedFormat
	}
	return ""
}

func skippedTextureResizeResult(path string, metadata ddsMetadata, message string) TextureResizeResult {
	return TextureResizeResult{
		TargetPath: path, Processed: 1, Skipped: 1,
		Files: []TextureResizeFileResult{{
			FilePath: path, Status: "skipped", OriginalWidth: metadata.width, OriginalHeight: metadata.height,
			OutputWidth: metadata.width, OutputHeight: metadata.height, OriginalFormat: metadata.format,
			OutputFormat: metadata.format, Message: lo.ToPtr(message),
		}},
	}
}

type limitedTextureBuffer struct {
	buffer bytes.Buffer
	limit  int
}

func (b *limitedTextureBuffer) Write(data []byte) (int, error) {
	if b.buffer.Len()+len(data) > b.limit {
		remaining := max(0, b.limit-b.buffer.Len())
		if remaining > 0 {
			_, _ = b.buffer.Write(data[:remaining])
		}
		return remaining, errors.New("texture helper output exceeded limit")
	}
	return b.buffer.Write(data)
}

func (b *limitedTextureBuffer) Bytes() []byte { return b.buffer.Bytes() }

func (b *limitedTextureBuffer) String() string { return b.buffer.String() }

var _ io.Writer = (*limitedTextureBuffer)(nil)
