package discord

import "orc/internal/core"

// SubjectLinks links discord:<guild>:<thread> subjects to their thread.
type SubjectLinks struct{}

// NewSubjectLinks returns the subject links of Discord.
func NewSubjectLinks() SubjectLinks { return SubjectLinks{} }

// SubjectLink returns the link of a discord subject.
func (SubjectLinks) SubjectLink(subject string) (core.Link, bool) {
	guild, thread, err := ParseThread(subject)
	if err != nil || subject != FormatThread(guild, thread) {
		return core.Link{}, false
	}
	return core.Link{Label: "Discord thread", System: SourceName, Kind: core.LinkKindThread,
		URL: "https://discord.com/channels/" + guild + "/" + thread}, true
}
