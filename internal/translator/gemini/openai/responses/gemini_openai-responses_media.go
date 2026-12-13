package responses

import (
	"encoding/base64"
	"net/url"
	"path/filepath"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v7/internal/misc"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"
)

func firstNonEmpty(values ...string) string {
	for _, value := range values {
		if strings.TrimSpace(value) != "" {
			return strings.TrimSpace(value)
		}
	}
	return ""
}

func isDataURL(raw string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(raw)), "data:")
}

func isRemoteURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") || strings.HasPrefix(lower, "gs://")
}

func isGenericMIME(mimeType string) bool {
	switch strings.ToLower(strings.TrimSpace(mimeType)) {
	case "", "application/octet-stream", "binary/octet-stream":
		return true
	default:
		return false
	}
}

func firstNonGenericFormat(values ...string) string {
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value != "" && !isGenericMIME(value) {
			return value
		}
	}
	return ""
}

func parseOpenAIResponsesDataURL(rawURL string) (string, string) {
	trimmed := strings.TrimSpace(rawURL)
	if len(trimmed) < 5 || !strings.EqualFold(trimmed[:5], "data:") {
		return "", ""
	}
	metadata, payload, found := strings.Cut(trimmed[5:], ",")
	if !found || strings.TrimSpace(payload) == "" {
		return "", ""
	}
	payload = strings.TrimSpace(payload)
	fields := strings.Split(metadata, ";")
	mimeType := strings.TrimSpace(fields[0])
	isBase64 := false
	for _, field := range fields[1:] {
		if strings.EqualFold(strings.TrimSpace(field), "base64") {
			isBase64 = true
			break
		}
	}
	if !isBase64 {
		return "", ""
	}
	if _, err := base64.StdEncoding.DecodeString(payload); err != nil {
		if _, rawErr := base64.RawStdEncoding.DecodeString(payload); rawErr != nil {
			return "", ""
		}
	}
	return mimeType, payload
}

func isResponsesContentPartType(itemType string) bool {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "input_text", "output_text", "text",
		"input_image", "image_url", "image",
		"input_audio", "audio",
		"input_video", "video_url", "video",
		"input_file", "file":
		return true
	default:
		return false
	}
}

func isResponsesAttachmentPartType(itemType string) bool {
	switch strings.ToLower(strings.TrimSpace(itemType)) {
	case "input_image", "image_url", "image",
		"input_audio", "audio",
		"input_video", "video_url", "video",
		"input_file", "file":
		return true
	default:
		return false
	}
}

func normalizeDataFormatToMIME(format string) string {
	format = strings.TrimSpace(format)
	if format == "" || isGenericMIME(format) {
		return ""
	}
	if strings.Contains(format, "/") {
		return format
	}
	lower := strings.ToLower(format)
	switch lower {
	case "jpg", "jpeg":
		return "image/jpeg"
	case "wav":
		return "audio/wav"
	case "mp3":
		return "audio/mpeg"
	case "mp4":
		return "video/mp4"
	case "webm":
		return "video/webm"
	case "pdf":
		return "application/pdf"
	}
	return misc.MimeTypes[lower]
}

func openAIResponsesImageMimeType(format, filename string) string {
	if mimeType := normalizeDataFormatToMIME(format); strings.HasPrefix(mimeType, "image/") {
		return mimeType
	}
	if filename != "" {
		if mimeType := normalizeDataFormatToMIME(strings.TrimPrefix(filepath.Ext(filename), ".")); strings.HasPrefix(mimeType, "image/") {
			return mimeType
		}
	}
	return "image/png"
}

func openAIResponsesAudioMimeType(format, filename string) string {
	if mimeType := normalizeDataFormatToMIME(format); strings.HasPrefix(mimeType, "audio/") {
		return mimeType
	}
	if filename != "" {
		if mimeType := normalizeDataFormatToMIME(strings.TrimPrefix(filepath.Ext(filename), ".")); strings.HasPrefix(mimeType, "audio/") {
			return mimeType
		}
	}
	lower := strings.ToLower(strings.TrimSpace(format))
	switch lower {
	case "pcm16", "pcm":
		return "audio/pcm"
	case "g711_ulaw", "g711_alaw":
		return "audio/basic"
	case "opus":
		return "audio/opus"
	case "m4a":
		return "audio/mp4"
	case "wma":
		return "audio/x-ms-wma"
	}
	return "audio/wav"
}

func openAIResponsesVideoMimeType(format, filename string) string {
	if mimeType := normalizeDataFormatToMIME(format); strings.HasPrefix(mimeType, "video/") {
		return mimeType
	}
	if filename != "" {
		if mimeType := normalizeDataFormatToMIME(strings.TrimPrefix(filepath.Ext(filename), ".")); strings.HasPrefix(mimeType, "video/") {
			return mimeType
		}
	}
	lower := strings.ToLower(strings.TrimSpace(format))
	switch lower {
	case "mov", "quicktime":
		return "video/quicktime"
	case "avi", "x-msvideo":
		return "video/x-msvideo"
	case "mpeg":
		return "video/mpeg"
	case "ogg":
		return "video/ogg"
	case "mkv", "x-matroska":
		return "video/x-matroska"
	case "flv", "x-flv":
		return "video/x-flv"
	case "3gpp":
		return "video/3gpp"
	}
	return "video/mp4"
}

func openAIResponsesFileMimeType(block gjson.Result, filename string) string {
	fileObject := block.Get("file")
	format := firstNonGenericFormat(
		block.Get("mime_type").String(),
		fileObject.Get("mime_type").String(),
		block.Get("format").String(),
		fileObject.Get("format").String(),
	)
	if mimeType := normalizeDataFormatToMIME(format); mimeType != "" {
		return mimeType
	}
	if filename != "" {
		if mimeType := normalizeDataFormatToMIME(strings.TrimPrefix(filepath.Ext(filename), ".")); mimeType != "" {
			return mimeType
		}
	}
	return "application/octet-stream"
}

func openAIResponsesMediaURL(block gjson.Result, objectKey string) string {
	object := block.Get(objectKey)
	for _, candidate := range []gjson.Result{
		block.Get(objectKey + ".url"),
		block.Get(objectKey),
		object.Get("url"),
		block.Get("url"),
	} {
		if candidate.Exists() && candidate.Type == gjson.String && strings.TrimSpace(candidate.String()) != "" {
			return strings.TrimSpace(candidate.String())
		}
	}
	return ""
}

func openAIResponsesMediaData(block gjson.Result, objectKey string) string {
	object := block.Get(objectKey)
	data := firstNonEmpty(object.Get("data").String(), block.Get("data").String())
	if data == "" && block.Get("source.type").String() == "base64" {
		data = block.Get("source.data").String()
	}
	return data
}

func openAIResponsesMimeTypeForPart(blockType, format, filename string, block gjson.Result) string {
	switch blockType {
	case "input_image", "image_url", "image":
		return openAIResponsesImageMimeType(format, filename)
	case "input_audio", "audio":
		return openAIResponsesAudioMimeType(format, filename)
	case "input_video", "video_url", "video":
		return openAIResponsesVideoMimeType(format, filename)
	case "input_file", "file":
		return openAIResponsesFileMimeType(block, filename)
	default:
		if mimeType := normalizeDataFormatToMIME(format); mimeType != "" {
			return mimeType
		}
		return "application/octet-stream"
	}
}

func openAIResponsesPartFromBlock(block gjson.Result) ([]byte, bool) {
	blockType := strings.ToLower(strings.TrimSpace(block.Get("type").String()))
	if !isResponsesAttachmentPartType(blockType) {
		return nil, false
	}

	objectKey := blockType
	switch blockType {
	case "input_image":
		objectKey = "image_url"
	case "image_url":
		objectKey = "image_url"
	case "input_audio":
		objectKey = "audio_url"
	case "input_video":
		objectKey = "video_url"
	case "video_url":
		objectKey = "video_url"
	case "audio":
		objectKey = "audio"
	case "video":
		objectKey = "video"
	case "file":
		objectKey = "file"
	}

	filename := firstNonEmpty(block.Get("filename").String(), block.Get("file.filename").String())
	format := firstNonGenericFormat(
		block.Get("format").String(),
		block.Get("mime_type").String(),
		block.Get(blockType+".format").String(),
		block.Get(blockType+".mime_type").String(),
		block.Get(objectKey+".format").String(),
		block.Get(objectKey+".mime_type").String(),
		block.Get("source.media_type").String(),
	)

	rawURL := openAIResponsesMediaURL(block, objectKey)
	if rawURL == "" && (blockType == "file" || blockType == "input_file") {
		rawURL = firstNonEmpty(
			block.Get("file_url.url").String(),
			block.Get("file_url").String(),
			block.Get("file.file_url").String(),
		)
	}
	if rawURL != "" {
		if filename == "" {
			filename = responsesFilenameFromURL(rawURL)
		}
		if isDataURL(rawURL) {
			mimeType, data := parseOpenAIResponsesDataURL(rawURL)
			if data == "" {
				return nil, false
			}
			if isGenericMIME(mimeType) {
				mimeType = openAIResponsesMimeTypeForPart(blockType, format, filename, block)
			}
			return geminiResponsesInlineDataPart(mimeType, data), true
		}
		if isRemoteURL(rawURL) {
			mimeType := openAIResponsesMimeTypeForPart(blockType, format, filename, block)
			return geminiResponsesFileDataPart(mimeType, rawURL), true
		}
	}

	data := openAIResponsesMediaData(block, objectKey)
	if data == "" {
		data = firstNonEmpty(
			block.Get(blockType+".data").String(),
			block.Get("input_audio.data").String(),
			block.Get("input_video.data").String(),
			block.Get("file_data").String(),
			block.Get("file.file_data").String(),
		)
	}
	if data == "" {
		return nil, false
	}
	if isDataURL(data) {
		mimeType, decoded := parseOpenAIResponsesDataURL(data)
		if decoded == "" {
			return nil, false
		}
		if isGenericMIME(mimeType) {
			mimeType = openAIResponsesMimeTypeForPart(blockType, format, filename, block)
		}
		return geminiResponsesInlineDataPart(mimeType, decoded), true
	}
	return geminiResponsesInlineDataPart(openAIResponsesMimeTypeForPart(blockType, format, filename, block), data), true
}

func responsesFilenameFromURL(rawURL string) string {
	parsed, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil || parsed.Path == "" {
		return ""
	}
	return filepath.Base(parsed.Path)
}

func geminiResponsesInlineDataPart(mimeType, data string) []byte {
	part := []byte(`{"inline_data":{"mime_type":"","data":""}}`)
	part, _ = sjson.SetBytes(part, "inline_data.mime_type", mimeType)
	part, _ = sjson.SetBytes(part, "inline_data.data", data)
	return part
}

func geminiResponsesFileDataPart(mimeType, fileURI string) []byte {
	part := []byte(`{"file_data":{"mime_type":"","file_uri":""}}`)
	part, _ = sjson.SetBytes(part, "file_data.mime_type", mimeType)
	part, _ = sjson.SetBytes(part, "file_data.file_uri", fileURI)
	return part
}

func openAIResponsesFileID(block gjson.Result) string {
	return firstNonEmpty(block.Get("file_id").String(), block.Get("file.id").String())
}
