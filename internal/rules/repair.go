package rules

import "fmt"

// Repair mode (docs/47 R-D5, R-D6). The gate runs a task in repair mode only
// when orchd says so (gate.Options.RepairBase, set from a signed
// <task>.repair.json; never from .aigate.yml, agent output or a CLI flag).
// Then exactly two base rules are not violations: base_not_green and
// base_unreliable. Every head rule, the regression rules and the protected
// file approval stay as they are. Two rules exist only in repair mode:
//
//   - repair_head_failing: a required check's head still has a failed test
//     that the normal rules would waive because it was not passing at base
//     either. With the base rules relaxed, waiving it would let a repair
//     that leaves the base red pass; a repair passes only on a green head.
//   - repair_too_large: the change is over RepairMaxFiles paths or
//     RepairMaxLines added plus deleted lines (a binary path counts as over
//     the line cap: it has no line count). It cannot be approved.

const (
	RuleBaseNotGreen      = "base_not_green"
	RuleBaseUnreliable    = "base_unreliable"
	RuleRepairHeadFailing = "repair_head_failing"
	RuleRepairTooLarge    = "repair_too_large"

	RepairMaxFiles = 5
	RepairMaxLines = 150
)

// RelaxedInRepair reports whether rule is one of the two base rules repair
// mode relaxes. No other rule is ever relaxed.
func RelaxedInRepair(rule string) bool { return rule == RuleBaseNotGreen || rule == RuleBaseUnreliable }

// repairHeadFailing is the repair_head_failing violation for the waived ids
// that failed at head, if any.
func repairHeadFailing(head Results, waived []string) []Violation {
	var ids []string
	for _, id := range waived {
		if head[id] == Failed {
			ids = append(ids, id)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	return []Violation{viol(RuleRepairHeadFailing, CategoryBehavior,
		"복구 작업인데 head에서 실패하는 테스트가 남아 있습니다(base에서도 실패하던 테스트)", ids)}
}

// RepairScope returns the repair_too_large violation when the change is over
// the caps (files paths, lines added plus deleted, binary paths among them).
func RepairScope(files int, lines int64, binary int) (Violation, bool) {
	if files <= RepairMaxFiles && lines <= RepairMaxLines && binary == 0 {
		return Violation{}, false
	}
	d := fmt.Sprintf("복구 작업의 변경이 상한(파일 %d개, %d줄)을 넘습니다: 파일 %d개, %d줄", RepairMaxFiles, RepairMaxLines, files, lines)
	if binary > 0 {
		d += fmt.Sprintf(", 바이너리 %d개", binary)
	}
	return viol(RuleRepairTooLarge, CategoryIncomplete, d, nil), true
}
