package common

import (
	"net/url"
	"strings"

	"github.com/tidwall/gjson"
)

// IsHTTPURL reports whether raw is an absolute HTTP(S) URL with a host.
func IsHTTPURL(raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || parsed == nil || parsed.Host == "" {
		return false
	}
	return parsed.Scheme == "http" || parsed.Scheme == "https"
}

// ClaudeDocumentHeader formats optional title and context metadata for a Claude
// document block.
func ClaudeDocumentHeader(part gjson.Result) string {
	title := strings.TrimSpace(part.Get("title").String())
	contextText := strings.TrimSpace(part.Get("context").String())
	if title == "" && contextText == "" {
		return ""
	}
	var builder strings.Builder
	if title != "" {
		builder.WriteString("Document: ")
		builder.WriteString(title)
	}
	if contextText != "" {
		if builder.Len() > 0 {
			builder.WriteByte('\n')
		}
		builder.WriteString("Context: ")
		builder.WriteString(contextText)
	}
	return builder.String()
}

// ClaudeDocumentTextBlock returns the text carried by a Claude document whose
// source type is "text", including optional title/context metadata.
func ClaudeDocumentTextBlock(part gjson.Result) (string, bool) {
	source := part.Get("source")
	if source.Get("type").String() != "text" {
		return "", false
	}
	data := source.Get("data").String()
	if strings.TrimSpace(data) == "" {
		return "", false
	}
	if header := ClaudeDocumentHeader(part); header != "" {
		return header + "\n" + data, true
	}
	return data, true
}

// ExpandClaudeContentDocument walks a Claude document whose source type is
// "content" and emits nested text/image parts. The title/context header is
// emitted once before the first successfully converted part.
func ExpandClaudeContentDocument(
	part gjson.Result,
	emitText func(string),
	convertImage func(gjson.Result) ([]byte, bool),
	emitImage func([]byte),
	onImageDrop func(),
) bool {
	source := part.Get("source")
	if source.Get("type").String() != "content" {
		return false
	}
	content := source.Get("content")
	if !content.Exists() {
		return false
	}

	header := ClaudeDocumentHeader(part)
	headerEmitted := false
	emitHeader := func() {
		if header == "" || headerEmitted {
			return
		}
		emitText(header)
		headerEmitted = true
	}

	emitted := false
	emitTextValue := func(text string) {
		if strings.TrimSpace(text) == "" {
			return
		}
		emitHeader()
		emitText(text)
		emitted = true
	}

	if content.Type == gjson.String {
		emitTextValue(content.String())
		return emitted
	}
	if !content.IsArray() {
		return false
	}

	content.ForEach(func(_, item gjson.Result) bool {
		if item.Type == gjson.String {
			emitTextValue(item.String())
			return true
		}
		if !item.IsObject() {
			return true
		}
		switch item.Get("type").String() {
		case "text":
			emitTextValue(item.Get("text").String())
		case "image":
			if convertImage == nil || emitImage == nil {
				if onImageDrop != nil {
					onImageDrop()
				}
				return true
			}
			if converted, ok := convertImage(item); ok {
				emitHeader()
				emitImage(converted)
				emitted = true
			} else if onImageDrop != nil {
				onImageDrop()
			}
		}
		return true
	})
	return emitted
}
