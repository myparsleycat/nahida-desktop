package mod

import (
	"mime"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"

	"github.com/google/uuid"
)

var archiveExtRE = regexp.MustCompile(`(?i)\.(tar\.gz|tar\.bz2|tar\.xz|tgz|tbz2|txz)$`)

func parseContentLength(contentLength string) *int64 {
	if contentLength == "" {
		return nil
	}
	size, err := strconv.ParseInt(contentLength, 10, 64)
	if err != nil || size <= 0 {
		return nil
	}
	return &size
}

func contentDispositionFilename(contentDisposition string) string {
	_, params, err := mime.ParseMediaType(contentDisposition)
	if err == nil {
		return strings.TrimSpace(params["filename"])
	}

	// Some servers repeat parameters or omit quotes around names containing spaces.
	var fallback string
	for parameter := range strings.SplitSeq(contentDisposition, ";") {
		key, value, ok := strings.Cut(parameter, "=")
		key = strings.ToLower(strings.TrimSpace(key))
		if !ok || (key != "filename" && key != "filename*") {
			continue
		}
		_, params, err := mime.ParseMediaType("attachment;" + parameter)
		name := strings.TrimSpace(params["filename"])
		if err != nil {
			if key != "filename" || strings.ContainsRune(value, '"') {
				continue
			}
			name = strings.TrimSpace(value)
		}
		if key == "filename*" && name != "" {
			return name
		}
		if fallback == "" {
			fallback = name
		}
	}
	return fallback
}

func parseDownloadFileName(rawURL string, sanitize func(string) string, contentDisposition string) string {
	if name := contentDispositionFilename(contentDisposition); name != "" {
		return sanitize(name)
	}
	parsed, err := url.Parse(rawURL)
	if err != nil {
		return "download"
	}
	rawFileName := filepath.Base(parsed.Path)
	if rawFileName == "" || rawFileName == "." || rawFileName == "/" {
		rawFileName = "download"
	}
	if decoded, err := url.PathUnescape(rawFileName); err == nil {
		rawFileName = decoded
	}
	return sanitize(rawFileName)
}

func createSiblingTempPath(targetPath, suffix string) string {
	return filepath.Join(filepath.Dir(targetPath), filepath.Base(targetPath)+"."+suffix+"-"+uuid.NewString())
}

func getDownloadTempExtension(fileName string) string {
	if match := archiveExtRE.FindString(fileName); match != "" {
		return match
	}
	if ext := filepath.Ext(fileName); ext != "" {
		return ext
	}
	return ".download"
}

func getStagingPaths(fileName string, sanitize func(string) string) (stagingPath, stagedDownloadPath string) {
	stagingRoot := filepath.Join(os.TempDir(), "nahida-desktop-downloads")
	stagingPath = filepath.Join(stagingRoot, sanitize(fileName)+".staging-"+uuid.NewString())
	return stagingPath, filepath.Join(stagingPath, fileName)
}

// previewTargetDir is the staged mod folder that receives the GameBanana preview. A download that stayed a
// single file has no folder of its own; writing the preview next to it would land in the destination group
// and replace that group's preview.
func previewTargetDir(stagedPath string) (string, bool) {
	info, err := os.Stat(stagedPath)
	return stagedPath, err == nil && info.IsDir()
}

func archiveRootName(fileName string, sanitize func(string) string) string {
	sanitized := sanitize(fileName)
	without := regexp.MustCompile(`(?i)\.(zip|7z|rar)$`).ReplaceAllString(sanitized, "")
	if without == "" {
		return sanitized
	}
	return without
}
