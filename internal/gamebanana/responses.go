package gamebanana

import (
	"encoding/json"
	"slices"
	"strconv"
	"strings"
)

type Number int64

func (n *Number) UnmarshalJSON(data []byte) error {
	text := string(data)
	if data[0] == '"' {
		if err := json.Unmarshal(data, &text); err != nil {
			return err
		}
		text = strings.TrimSpace(text)
	}
	if number, err := strconv.ParseInt(text, 10, 64); err == nil {
		*n = Number(number)
		return nil
	}
	number, err := strconv.ParseFloat(text, 64)
	if err != nil {
		return err
	}
	*n = Number(number)
	return nil
}

type PostStatus string

func (s *PostStatus) UnmarshalJSON(data []byte) error {
	if data[0] == '"' {
		return json.Unmarshal(data, (*string)(s))
	}
	var number float64
	if err := json.Unmarshal(data, &number); err != nil {
		return err
	}
	*s = PostStatus(strconv.FormatFloat(number, 'g', -1, 64))
	return nil
}

type Member struct {
	Name       string  `json:"_sName"`
	AvatarURL  string  `json:"_sAvatarUrl"`
	ProfileURL *string `json:"_sProfileUrl"`
}

type PreviewImage struct {
	BaseURL string `json:"_sBaseUrl"`
	URL     string `json:"_sUrl"`
	Caption string `json:"_sCaption"`
	File    string `json:"_sFile"`
	File100 string `json:"_sFile100"`
	File220 string `json:"_sFile220"`
	File530 string `json:"_sFile530"`
}

type PreviewMedia struct {
	Screenshots []PreviewImage `json:"screenshots"`
}

func (p *PreviewMedia) UnmarshalJSON(data []byte) error {
	if data[0] == '[' {
		return json.Unmarshal(data, &p.Screenshots)
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	if screenshots, ok := fields["screenshots"]; ok {
		return json.Unmarshal(screenshots, &p.Screenshots)
	}
	if raw, ok := fields["screenshot"]; ok {
		var image PreviewImage
		if err := json.Unmarshal(raw, &image); err != nil {
			return err
		}
		p.Screenshots = []PreviewImage{image}
	}
	return nil
}

type Submission struct {
	ID           Number        `json:"_idRow"`
	ModelName    string        `json:"_sModelName"`
	Name         string        `json:"_sName"`
	Description  string        `json:"_sDescription"`
	Preview      *PreviewMedia `json:"_aPreviewContent"`
	Submitter    Member        `json:"_aSubmitter"`
	RootCategory *Category     `json:"_aRootCategory"`
	SubCategory  *Category     `json:"_aSubCategory"`
	DateAdded    *Number       `json:"_tsDateAdded"`
	DateModified *Number       `json:"_tsDateModified"`
	DateUpdated  *Number       `json:"_tsDateUpdated"`
	LikeCount    *Number       `json:"_nLikeCount"`
	PostCount    *Number       `json:"_nPostCount"`
	ViewCount    *Number       `json:"_nViewCount"`
}

type FeedMetadata struct {
	RecordCount Number `json:"_nRecordCount"`
	PerPage     Number `json:"_nPerpage"`
	IsComplete  bool   `json:"_bIsComplete"`
}

type Feed struct {
	Metadata FeedMetadata `json:"_aMetadata"`
	Records  []Submission `json:"_aRecords"`
}

type Category struct {
	ID         Number  `json:"_idRow"`
	Name       string  `json:"_sName"`
	ProfileURL string  `json:"_sProfileUrl"`
	IconURL    string  `json:"_sIconUrl"`
	ItemCount  *Number `json:"_nItemCount"`
}

type Game struct {
	ID   Number `json:"_idRow"`
	Name string `json:"_sName"`
}

type GameProfile struct {
	ID             Number     `json:"_idRow"`
	Name           string     `json:"_sName"`
	ProfileURL     string     `json:"_sProfileUrl"`
	RootCategories []Category `json:"_aModRootCategories"`
}

type GameOverview struct {
	Profile GameProfile  `json:"profile"`
	TopSubs []Submission `json:"topSubs"`
	Subfeed Feed         `json:"subfeed"`
}

type CategoryProfile struct {
	ID         Number `json:"_idRow"`
	Name       string `json:"_sName"`
	ProfileURL string `json:"_sProfileUrl"`
}

type CategoryMetadata struct {
	Profile    CategoryProfile `json:"profile"`
	Categories []Category      `json:"categories"`
}

type CategoryOverview struct {
	Profile    CategoryProfile `json:"profile"`
	Index      Feed            `json:"index"`
	Categories []Category      `json:"categories"`
}

type File struct {
	ID            Number  `json:"_idRow"`
	File          string  `json:"_sFile"`
	DownloadURL   string  `json:"_sDownloadUrl"`
	DownloadCount Number  `json:"_nDownloadCount"`
	DateAdded     Number  `json:"_tsDateAdded"`
	MD5           *string `json:"_sMd5Checksum"`
	Version       *string `json:"_sVersion"`
}

type ModProfile struct {
	ID               Number        `json:"_idRow"`
	Name             string        `json:"_sName"`
	ProfileURL       string        `json:"_sProfileUrl"`
	Text             string        `json:"_sText"`
	Preview          *PreviewMedia `json:"_aPreviewContent"`
	Category         Category      `json:"_aCategory"`
	Submitter        Member        `json:"_aSubmitter"`
	Game             Game          `json:"_aGame"`
	LikeCount        Number        `json:"_nLikeCount"`
	PostCount        Number        `json:"_nPostCount"`
	ViewCount        Number        `json:"_nViewCount"`
	DownloadCount    Number        `json:"_nDownloadCount"`
	AccessorHasLiked *bool         `json:"_bAccessorHasLiked"`
	Files            []File        `json:"_aFiles"`
}

type ModConfig struct {
	Access map[string]bool `json:"_aAccess"`
}

type ModOverview struct {
	Profile ModProfile `json:"profile"`
	Config  ModConfig  `json:"config"`
}

type Post struct {
	ID         Number     `json:"_idRow"`
	Status     PostStatus `json:"_nStatus"`
	Text       string     `json:"_sText"`
	Poster     *Member    `json:"_aPoster"`
	DateAdded  *Number    `json:"_tsDateAdded"`
	ReplyCount *Number    `json:"_nReplyCount"`
	Stamps     []struct {
		Count *Number `json:"_nCount"`
	} `json:"_aStamps"`
}

type Posts struct {
	Metadata FeedMetadata `json:"_aMetadata"`
	Records  []Post       `json:"_aRecords"`
}

func (p ModProfile) clone() *ModProfile {
	if p.Preview != nil {
		p.Preview = &PreviewMedia{Screenshots: slices.Clone(p.Preview.Screenshots)}
	}
	if p.Category.ItemCount != nil {
		p.Category.ItemCount = new(*p.Category.ItemCount)
	}
	if p.Submitter.ProfileURL != nil {
		p.Submitter.ProfileURL = new(*p.Submitter.ProfileURL)
	}
	if p.AccessorHasLiked != nil {
		p.AccessorHasLiked = new(*p.AccessorHasLiked)
	}
	p.Files = slices.Clone(p.Files)
	for i := range p.Files {
		file := &p.Files[i]
		if file.MD5 != nil {
			file.MD5 = new(*file.MD5)
		}
		if file.Version != nil {
			file.Version = new(*file.Version)
		}
	}
	return &p
}
