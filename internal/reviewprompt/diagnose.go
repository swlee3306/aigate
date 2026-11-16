package reviewprompt

// Base failure diagnosis (docs/43): what orchd (which gathers the facts) and
// the broker (diagnose_base: limits, prompt, parse) must agree on. Pure
// constants, no I/O.

// Facts limits (D-D2, D-D3). orchd cuts to these; the broker refuses more.
const (
	// DiagnoseMaxInputBytes caps the whole diagnose_base argument object.
	DiagnoseMaxInputBytes = 24 * 1024
	// DiagnoseMaxTailBytes caps the output tail of one violation.
	DiagnoseMaxTailBytes = 1536
	// DiagnoseMaxTailsBytes caps the tails of all violations together.
	DiagnoseMaxTailsBytes = 4 * 1024
	// DiagnoseMaxHistoryBytes caps the log and stat lines together.
	DiagnoseMaxHistoryBytes = 3 * 1024
	// DiagnoseMaxFiles caps the file names of the base tree.
	DiagnoseMaxFiles = 80
	// DiagnoseMaxViolations, DiagnoseMaxChecks cap the two lists.
	DiagnoseMaxViolations = 12
	DiagnoseMaxChecks     = 12
	// DiagnoseMaxLine caps one log or stat line (bytes).
	DiagnoseMaxLine = 300
)

// Model output limits (D-D4), in characters.
const (
	DiagnoseMaxAnalysis = 4000
	DiagnoseMaxCause    = 300
	DiagnoseMaxProposal = 400
)

// DiagnoseRules are the violation rules that start a diagnosis (D-D1).
var DiagnoseRules = []string{"base_not_green", "base_unreliable", "setup_or_collection_error"}

// DiagnoseTask is the diagnosis task itself (D-D4): the order of checks, the
// evidence rule and the confidence rule. The broker puts its data-handling
// rules (markers, prompt-injection defense) before it and the output format
// after it.
const DiagnoseTask = `You diagnose why the checks of a repository's base commit (the branch a task started from) are not green, for a human who must fix it. You only explain; nothing is changed by you.

Work in this order:
1. Read the failing check output: which check failed on the base and why (the error message, the failing test or the import or collection error).
2. Look at the recent history and the last merge for the change that most likely caused it.
3. Decide whether the cause is a removed or renamed name (function, class, module, file) or a dependency or environment problem, and say which.

Rules:
- "analysis" is your private working note: keep it under 1500 characters. It is never shown.
- "cause" is one sentence naming the most likely cause.
- "proposal" says concretely how to fix it: which file, which function or name, and what to do.
- "evidence" is one line or fragment copied verbatim from the given check output, history or change statistics (at most 120 characters). Do not paraphrase, shorten or invent it. If nothing fits, return an empty string.
- Never write that you checked, ran or confirmed anything: you only read the given text. If the cause is a guess, set "confidence" to "low"; "high" only when the evidence shows the cause directly.
- Write cause and proposal in Korean, as plain text: no markdown, no code fences, no links, no mentions, no HTML.`
