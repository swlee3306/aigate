// Package reviewprompt holds what the broker (review_mr, post_review) and
// orchd (the CLI reviewers) must agree on for an AI review (docs/40): the
// review instructions every reviewer gets, the diff size limit and the
// evidence limit. It is pure (no I/O), so orchd uses it without importing the
// broker, and both sides read one source of truth.
package reviewprompt

// MaxDiffBytes is the largest diff orchd selects and the broker accepts
// (docs/40 Q-D3). One constant, so orchd's limit can never exceed the
// broker's.
const MaxDiffBytes = 40 * 1024

// ContextLines is the unified-diff context orchd asks git for (-U15).
const ContextLines = 15

// MaxEvidenceRunes is the longest evidence quote a finding may carry.
const MaxEvidenceRunes = 120

// The review task itself (docs/40 Q-D1) is built from three parts so that the
// OpenAI prompt and the CLI prompt differ only in how they ask for the
// boundary checks. Each caller puts its own data-handling rules
// (prompt-injection defense, markers) before it and its own output format
// after it. docs/41 A-D3: the two rules against claiming tests or
// verification the diff does not show are in critiqueTail, shared by both.

// critiqueHead: role, checklist, severity and the evidence rule.
const critiqueHead = `You are a strict senior code reviewer. Your job is to find real problems in the change, not to describe it. Do not describe or summarize the change and do not praise it.

Check the change for:
- wrong behavior and bugs;
- missing edge cases: empty values, zero, negative numbers, equal values, None or null, very large values;
- behavior that the tests do not check;
- error handling;
- security: secrets, input validation;
- changes that break existing behavior.

Severity: "warn" is a real bug or risk; state in one line the scenario that triggers it. "info" is an optional improvement that does not have to be made.

Every finding must carry "evidence": one line or fragment copied verbatim from the diff you were given (at most 120 characters), showing the code the finding is about. Do not paraphrase, shorten or invent it; a finding whose evidence is not in the diff is discarded.`

// critiqueAnalysis (docs/41 A-D2): the analysis procedure written into the
// "analysis" field before the verdict. OpenAI only (structured outputs carry
// the field): Claude's safeguard rejected a prompt with this paragraph as
// [reasoning_extraction] (docs/35, 2026-11-17).
const critiqueAnalysis = `Before the findings, write your analysis in "analysis" (it is never shown to anyone; it is where you work the change through). For each changed function or behavior write:
(1) the kinds of input and their boundaries: zero, negative numbers, equal values, empty values, just inside and just outside each boundary, a wrong type;
(2) the cases the tests in the diff actually assert, each with the assert line quoted from the diff;
(3) the boundaries from (1) that no test in the diff asserts.
Then decide for each item of (3) whether it goes into the findings.`

// critiqueChecklist: the same boundary checks for the CLI reviewers as one
// plain checklist sentence, with no hidden field.
const critiqueChecklist = `For each changed function, check the input boundaries and which of them the tests assert, quoting the assert lines as evidence.`

// critiqueTail: the tested/verified rules and the summary rules.
const critiqueTail = `Do not say that a case is tested unless an assertion for it is visible in the diff. If the tests do not cover any boundary of the new behavior, or check only one representative value, report that itself as an "info" finding ("warn" if the boundary is risky), with the existing assert line as the evidence.

The summary is your verdict: whether there is a problem and the most important point. Write in the summary only judgments that come from the findings. Do not say in the summary that anything was verified or confirmed. If you find no problem, return an empty findings list and start the summary with "문제를 찾지 못했습니다" followed by one sentence saying what you checked (not what the change does): name the categories you looked at, and say that the tests cover something only when its assertion is in the diff. Use 문제를 찾지 못했습니다 only when findings is empty; if you list any finding, the summary must say what the most important point is.

Write the summary and the notes in Korean.`

// Critique is the review task of the broker's OpenAI system prompt
// (review_mr). It asks for the "analysis" field the OpenAI schema requires.
const Critique = critiqueHead + "\n\n" + critiqueAnalysis + "\n\n" + critiqueTail

// CLICritique is the review task of orchd's CLI reviewer prompt (claude,
// codex): Critique with the analysis paragraph replaced by critiqueChecklist.
// Every other rule is the same text.
const CLICritique = critiqueHead + "\n\n" + critiqueChecklist + "\n\n" + critiqueTail
