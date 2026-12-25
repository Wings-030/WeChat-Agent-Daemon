package prompt

import (
	"fmt"
	"strings"
	"time"
)

const (
	AdminMarker            = "[Admin] "
	Assistant              = "Assistant"
	User                   = "User"
	Member                 = "Member"
	Current                = ">"
	FollowUp               = "+"
	Sticker                = "[Sticker]"
	notePreviewLabel       = "[WeChat note preview only. Full text and attachments unavailable.]"
	notePreviewUnavailable = "[WeChat note preview unavailable]"
	QuotedImage            = "[Quoted image]"
	QuotedImageUnavailable = "[Quoted image unavailable]"
	ImageUnavailable       = "[Image unavailable]"
	FileUnavailable        = "[File unavailable]"
	VoiceUnavailable       = "[Voice unavailable]"
	VoiceUnreadable        = "[Voice unreadable]"
	VoiceUnsupported       = "[Voice unsupported]"
	voiceLabel             = "[Voice]"
	voiceDuration          = "[Voice %ds]"
	imagePath              = "[Image: %s]"
	filePath               = "[File: %s]"
	quoteNamed             = "[Quote %s: %s]"
	quoteOnly              = "[Quote: %s]"
	memoryLine             = "- [%s/%s] %s"
	memoryHeader           = "[Memory]"
	profileHeader          = "[Profile]"
	taskHeader             = "[Task]"
	scheduledHeader        = "[Scheduled]"
	updateHeader           = "[System update]"
	messageHeader          = "[Message]"
)

func Voice(seconds int) string {
	if seconds <= 0 {
		return voiceLabel
	}
	return fmt.Sprintf(voiceDuration, seconds)
}
func Image(path string) string      { return fmt.Sprintf(imagePath, path) }
func File(path string) string       { return fmt.Sprintf(filePath, path) }
func Attachment(kind string) string { return "[" + kind + "]" }

func NotePreview(title, excerpt string) string {
	if title == "" && excerpt == "" {
		return notePreviewUnavailable
	}
	lines := []string{notePreviewLabel}
	if title != "" {
		lines = append(lines, title)
	}
	if excerpt != "" && excerpt != title {
		lines = append(lines, excerpt)
	}
	return strings.Join(lines, "\n")
}

func Quote(sender, text string) string {
	if sender == "" {
		return fmt.Sprintf(quoteOnly, text)
	}
	return fmt.Sprintf(quoteNamed, sender, text)
}
func Fact(scope, category, text string) string { return fmt.Sprintf(memoryLine, scope, category, text) }
func PatBack(sender string) string             { return fmt.Sprintf(Text("pat"), sender) }
func Task(text string) string                  { return taskHeader + "\n" + text }
func Scheduled(text string) string             { return scheduledHeader + "\n" + text }
func SystemUpdate(system, text string) string {
	return updateHeader + "\n" + system + "\n" + messageHeader + "\n" + text
}
func History(history, text string) string {
	block := Text("history") + "\n" + history
	if text != "" {
		block += "\n\n" + text
	}
	return block
}
func Turn(memory, profile, notes, text string) string {
	if m := strings.TrimSpace(memory); m != "" {
		memory = memoryHeader + "\n" + m
	}
	if p := strings.TrimSpace(profile); p != "" {
		profile = profileHeader + "\n" + p
	}
	return Join(memory, profile, notes, text)
}
func HistoryLine(sender, content string) string { return sender + ": " + content }

// ChatLine keeps continuation lines and untrusted names distinct from turn markers.
func ChatLine(at time.Time, name, id, mark, body string) (prefix, content string) {
	if strings.TrimSpace(name) == "" {
		name = id
	}
	stamp := ""
	if !at.IsZero() {
		stamp = at.Local().Format("01-02 15:04:05 ")
		if at.Local().Format(time.DateOnly) == time.Now().Format(time.DateOnly) {
			stamp = at.Local().Format("15:04 ")
		}
	}
	name = strings.Join(strings.Fields(name), " ")
	if strings.HasPrefix(name, Current) || strings.HasPrefix(name, FollowUp) || strings.HasPrefix(name, "[") {
		name = "\\" + name
	}
	body = strings.ReplaceAll(strings.ReplaceAll(body, "\r\n", "\n"), "\r", "\n")
	prefix = stamp + mark + name + ": "
	return prefix, strings.ReplaceAll(strings.TrimSpace(body), "\n", "\n  ")
}

// ContextFormats returns display copies of the built-in formats, never chat data.
func ContextFormats() map[string]string {
	return map[string]string{
		"sections": strings.Join([]string{Text("history"), memoryHeader, profileHeader, taskHeader, scheduledHeader, updateHeader, messageHeader}, "\n"),
		"speakers": strings.Join([]string{User, Assistant, Member}, "\n"),
		"group":    Current + " " + FollowUp,
		"memory":   memoryLine,
		"quote":    strings.Join([]string{quoteOnly, quoteNamed, QuotedImage, QuotedImageUnavailable}, "\n"),
		"media":    strings.Join([]string{Sticker, notePreviewLabel, notePreviewUnavailable, imagePath, ImageUnavailable, filePath, FileUnavailable, voiceLabel, voiceDuration, VoiceUnavailable, VoiceUnreadable, VoiceUnsupported}, "\n"),
	}
}

// LearningSample includes assistant replies only in private exchanges.
func LearningSample(group bool, body, reply string) string {
	if group {
		return HistoryLine(Member, body)
	}
	sample := HistoryLine(User, body)
	if reply != "" {
		sample += "\n" + HistoryLine(Assistant, reply)
	}
	return sample
}
