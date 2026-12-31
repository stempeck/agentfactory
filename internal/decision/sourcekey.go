package decision

import (
	"crypto/sha1"
	"encoding/hex"
	"strconv"
	"strings"
)

const sourceKeyHexLen = 12

func Anchor(question string) string {
	firstLine, _, _ := strings.Cut(question, "\n")
	return strings.ToLower(strings.Join(strings.Fields(firstLine), " "))
}

func MailSourceKey(mailID string) string {
	return LabelSourcePrefix + "mail:" + mailID
}

// The document path is hashed verbatim: RL-11 normalises only the anchor, and track refuses an unclean path so
// two spellings of one file cannot split a decision.
func DocSourceKey(path, question string) string {
	return LabelSourcePrefix + "doc:" + shortSHA1(path+"\x00"+Anchor(question))
}

func ReviewSourceKey(pr int, threadID string) string {
	return LabelSourcePrefix + "review:" + strconv.Itoa(pr) + ":" + threadID
}

func ReviewThreadOf(label string) (pr int, comment int64, ok bool) {
	rest, ok := strings.CutPrefix(label, LabelSourcePrefix+"review:")
	if !ok {
		return 0, 0, false
	}
	prText, idText, ok := strings.Cut(rest, ":")
	if !ok || !allDigits(prText) || !allDigits(idText) {
		return 0, 0, false
	}
	pr, err := strconv.Atoi(prText)
	if err != nil || pr == 0 {
		return 0, 0, false
	}
	comment, err = strconv.ParseInt(idText, 10, 64)
	if err != nil || comment == 0 {
		return 0, 0, false
	}
	return pr, comment, true
}

func PRSourceKey(pr int, question string) string {
	return LabelSourcePrefix + "pr:" + strconv.Itoa(pr) + ":" + shortSHA1(Anchor(question))
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// RL-11 gives the gate's form path the same normalisation as an anchor.
func GateSourceKey(agent, formPath string) string {
	return LabelSourcePrefix + "gate:" + agent + ":" + shortSHA1(Anchor(formPath))
}

func shortSHA1(s string) string {
	sum := sha1.Sum([]byte(s))
	return hex.EncodeToString(sum[:])[:sourceKeyHexLen]
}
