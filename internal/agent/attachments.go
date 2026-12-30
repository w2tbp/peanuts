package agent

import (
	"fmt"
	"strings"

	"peanuts/internal/channel"
)

// buildAttachmentsBlock renders the current message attachments for the system
// prompt. Only local cache paths are exposed; remote URLs are never handed to
// the model. Failed downloads degrade to a plain label.
func buildAttachmentsBlock(atts []channel.Attachment) string {
	if len(atts) == 0 {
		return ""
	}
	lines := make([]string, 0, len(atts))
	for _, att := range atts {
		kind := strings.ToLower(strings.TrimSpace(att.Kind))
		name := attachmentDisplayName(att.Filename)
		switch kind {
		case "voice", "audio":
			if asr := strings.TrimSpace(att.ASRText); asr != "" {
				lines = append(lines, "- 语音转写："+asr)
			} else {
				lines = append(lines, "- 语音消息（无转写内容）")
			}
		case "image":
			lines = append(lines, attachmentLine("图片", name, att.LocalPath))
		case "video":
			lines = append(lines, attachmentLine("视频", name, att.LocalPath))
		default:
			label := "文件"
			if att.Size > 0 && name != "" {
				label = fmt.Sprintf("文件（%s，%s）", name, formatAttachmentSize(att.Size))
				lines = append(lines, attachmentLineWithLabel(label, att.LocalPath))
				continue
			}
			lines = append(lines, attachmentLine(label, name, att.LocalPath))
		}
	}
	if len(lines) == 0 {
		return ""
	}
	return "[当前消息附件]\n" + strings.Join(lines, "\n")
}

func attachmentLine(label, name, localPath string) string {
	desc := label
	if name != "" {
		desc += "（" + name + "）"
	}
	return attachmentLineWithLabel(desc, localPath)
}

func attachmentLineWithLabel(desc, localPath string) string {
	if p := strings.TrimSpace(localPath); p != "" {
		return fmt.Sprintf("- %s：本地文件 %s", desc, p)
	}
	return fmt.Sprintf("- %s：未下载到本地，仅能参考文字描述", desc)
}

func attachmentDisplayName(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndexAny(name, "/\\"); i >= 0 {
		name = name[i+1:]
	}
	return name
}

func formatAttachmentSize(n int64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := int64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %cB", float64(n)/float64(div), "KMGTPE"[exp])
}
