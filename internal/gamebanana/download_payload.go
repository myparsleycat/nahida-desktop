package gamebanana

import (
	"context"
	"errors"
	"net/url"
	"strings"
)

type DownloadFileInput struct {
	ItemID    int    `json:"itemId"`
	FileID    int    `json:"fileId"`
	ModelName string `json:"modelName,omitempty"`
}

type DownloadFilePayload struct {
	FileURL      string  `json:"fileUrl"`
	Title        string  `json:"title"`
	CategoryName string  `json:"categoryName"`
	ImporterKey  *string `json:"importerKey"`
	PreviewURL   *string `json:"previewUrl"`
	ModID        int     `json:"modId"`
	ModPageURL   string  `json:"modPageUrl"`
	AuthorName   *string `json:"authorName"`
	AuthorURL    *string `json:"authorUrl"`
	FileMD5      *string `json:"fileMd5"`
	Version      *string `json:"version"`
}

func (g *GameBanana) GetDownloadFilePayload(ctx context.Context, input DownloadFileInput) (DownloadFilePayload, error) {
	model, err := normalizeModelName(input.ModelName)
	if err != nil {
		return DownloadFilePayload{}, err
	}
	profile := g.cachedModProfile(input.ItemID, model)
	if profile == nil {
		profile, err = g.fetchModProfile(ctx, input.ItemID, model)
		if err != nil {
			return DownloadFilePayload{}, err
		}
		g.cacheModProfile(input.ItemID, model, profile)
	}

	for _, file := range profile.Files {
		if int(file.ID) == input.FileID {
			return DownloadFilePayload{
				FileURL:      file.DownloadURL,
				Title:        file.File,
				CategoryName: profile.Category.Name,
				ImporterKey:  importerForGameBananaID(int(profile.Game.ID)),
				PreviewURL:   modPreviewURL(profile.Preview),
				ModID:        int(profile.ID),
				ModPageURL:   profile.ProfileURL,
				AuthorName:   &profile.Submitter.Name,
				AuthorURL:    profile.Submitter.ProfileURL,
				FileMD5:      file.MD5,
				Version:      file.Version,
			}, nil
		}
	}
	return DownloadFilePayload{}, errors.New("GAMEBANANA_FILE_NOT_FOUND")
}

func importerForGameBananaID(id int) *string {
	for _, game := range games {
		if game.ID == id {
			name := game.Importer
			return &name
		}
	}
	return nil
}

func modPreviewURL(media *PreviewMedia) *string {
	if media == nil || len(media.Screenshots) == 0 {
		return nil
	}
	preview := media.Screenshots[0]
	var relative string
	for _, value := range []string{preview.File, preview.File530, preview.File220, preview.URL} {
		lower := strings.ToLower(value)
		if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
			return &value
		}
		if relative == "" {
			relative = value
		}
	}
	base := preview.BaseURL
	if relative == "" || base == "" {
		if strings.HasPrefix(strings.ToLower(base), "http://") || strings.HasPrefix(strings.ToLower(base), "https://") {
			return &base
		}
		return nil
	}
	if !strings.HasSuffix(base, "/") {
		base += "/"
	}
	resolved, err := url.Parse(base)
	if err != nil {
		return nil
	}
	ref, err := url.Parse(relative)
	if err != nil {
		return nil
	}
	joined := resolved.ResolveReference(ref).String()
	return &joined
}
