package tool

import "strings"

type LineEnding string

const (
	LineEndingLF   LineEnding = "\n"
	LineEndingCRLF LineEnding = "\r\n"
)

func DetectLineEnding(content string) LineEnding {
	lf := strings.Index(content, "\n")
	if lf == -1 {
		return LineEndingLF
	}
	crlf := strings.Index(content, "\r\n")
	if crlf == -1 {
		return LineEndingLF
	}
	if crlf < lf {
		return LineEndingCRLF
	}
	return LineEndingLF
}

func NormalizeToLF(content string) string {
	content = strings.ReplaceAll(content, "\r\n", "\n")
	content = strings.ReplaceAll(content, "\r", "\n")
	return content
}

func RestoreLineEndings(content string, ending LineEnding) string {
	if ending == LineEndingCRLF {
		return strings.ReplaceAll(content, "\n", "\r\n")
	}
	return content
}

const utf8BOM = "\uFEFF"

func StripBOM(content string) (bom, text string) {
	if strings.HasPrefix(content, utf8BOM) {
		return utf8BOM, content[len(utf8BOM):]
	}
	return "", content
}
