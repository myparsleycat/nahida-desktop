package modini

import "strings"

// libraryReferencePrefixes are the lowercase words that qualify a namespaced symbol,
// as in CommandList\RabbitFX\Run or $\TexFx\glow.
var libraryReferencePrefixes = map[string]bool{
	"$": true, "resource": true, "commandlist": true, "customshader": true, "textureoverride": true,
	"shaderoverride": true, "shaderregex": true, "preset": true, "key": true, "constants": true, "present": true,
}

func References(line, namespace string) bool {
	needle := `\` + namespace + `\`
	for start := 0; ; {
		at := strings.Index(line[start:], needle)
		if at < 0 {
			break
		}
		at += start
		prefix := at
		for prefix > 0 && (line[prefix-1] == '$' || line[prefix-1] >= 'a' && line[prefix-1] <= 'z') {
			prefix--
		}
		if libraryReferencePrefixes[line[prefix:at]] {
			return true
		}
		start = at + 1
	}
	return false
}

// Code returns line without its trailing comment, with each quoted string replaced by
// a space. It follows the namespace package: ; and # start a comment anywhere outside
// quotes, except in WWMI's #Pool resource queries.
func Code(line string) string {
	if !strings.ContainsAny(line, `;#"'`) {
		return line
	}
	var code strings.Builder
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '#' && len(line)-i >= 5 && strings.EqualFold(line[i:i+5], "#pool"):
			code.WriteByte(c)
		case c == ';' || c == '#':
			return code.String()
		case c == '"' || c == '\'':
			end := strings.IndexByte(line[i+1:], c)
			if end < 0 {
				return code.String()
			}
			i += end + 1
			code.WriteByte(' ')
		default:
			code.WriteByte(c)
		}
	}
	return code.String()
}

func Namespace(line string) (string, bool) {
	key, value, found := strings.Cut(Code(line), "=")
	if !found || !strings.EqualFold(strings.TrimSpace(key), "namespace") {
		return "", false
	}
	return strings.TrimSpace(value), true
}
