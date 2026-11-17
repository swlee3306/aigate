package registrymsg

import "regexp"

// The repair_task change (docs/47 R-D2): {task, base, prompt_sha256}, every
// field a string. task is the failed task's number (no sign, no leading zero,
// at most 9 digits), base is the red base commit (40 lowercase hex) and
// prompt_sha256 is the SHA-256 of the instruction's UTF-8 bytes (64 lowercase
// hex). The instruction itself is never part of a change or message.

var (
	repairTaskRE = regexp.MustCompile(`^[1-9][0-9]{0,8}$`)
	repairBaseRE = regexp.MustCompile(`^[0-9a-f]{40}$`)
)

// ValidRepairTaskNumber reports whether s is a task number as repair_task signs it.
func ValidRepairTaskNumber(s string) bool { return repairTaskRE.MatchString(s) }

// ValidRepairBase reports whether s is a base commit as repair_task signs it.
func ValidRepairBase(s string) bool { return repairBaseRE.MatchString(s) }

func validRepairField(name, s string) bool {
	switch name {
	case "task":
		return repairTaskRE.MatchString(s)
	case "base":
		return repairBaseRE.MatchString(s)
	case "prompt_sha256":
		return hashRE.MatchString(s)
	}
	return false
}
