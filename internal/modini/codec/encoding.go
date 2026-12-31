package codec

import (
	"bytes"
	"errors"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/encoding/simplifiedchinese"

	"nahida.live/desktop/internal/modini"
)

type Encoding struct {
	Name    string
	BOM     bool
	Newline string
}

// The menu maker and ZZMI fixer accept legacy GBK sources. Keeping this decoder
// separate avoids linking the conversion tables into the elevated loader.
func Decode(data []byte) (string, Encoding, error) {
	if modini.IsUTF16(data) {
		return "", Encoding{}, modini.ErrUTF16
	}
	body, bom := bytes.CutPrefix(data, []byte(modini.UTF8BOM))
	format := Encoding{Name: "utf8", BOM: bom, Newline: "lf"}
	if pairs := bytes.Count(body, []byte("\r\n")); pairs != 0 {
		format.Newline = "crlf"
		if pairs != bytes.Count(body, []byte("\n")) {
			format.Newline = "mixed"
		}
	}
	if utf8.Valid(body) {
		return string(body), format, nil
	}
	if bom {
		return "", Encoding{}, errors.New("invalid UTF-8 in INI with UTF-8 BOM")
	}

	decoded, err := simplifiedchinese.GBK.NewDecoder().Bytes(body)
	if err != nil {
		return "", Encoding{}, err
	}
	if bytes.ContainsRune(decoded, utf8.RuneError) {
		return "", Encoding{}, errors.New("INI is neither UTF-8 nor GBK")
	}
	format.Name = "gbk"
	return string(decoded), format, nil
}

func (e Encoding) Encode(text string) ([]byte, error) {
	if e.Newline != "mixed" {
		text = strings.ReplaceAll(text, "\r\n", "\n")
		if e.Newline == "crlf" {
			text = strings.ReplaceAll(text, "\n", "\r\n")
		}
	}
	if e.Name == "gbk" {
		return simplifiedchinese.GBK.NewEncoder().Bytes([]byte(text))
	}
	if e.BOM {
		return []byte(modini.UTF8BOM + text), nil
	}
	return []byte(text), nil
}
