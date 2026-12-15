// automerge.js: what the fixed codes auto merge records mean (docs/79). Shared by the plan screen and the task detail.
// Only the shape-checked codes are ever read; the sentences are fixed text, never the server's.
export const AUTO_MERGE_ACT = ' 확인한 뒤 병합 요청을 직접 병합하세요.';
export const AUTO_MERGE_WHY = {
  cap_reached: '하루 자동 병합 상한에 걸려 자동으로 병합되지 않았습니다. 병합 요청을 직접 병합하세요.',
  review_warn: '자동 리뷰에 경고가 있어 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  too_large: '변경이 너무 커서(파일 5개·150줄 초과) 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  review_incomplete: '자동 리뷰가 끝나지 않아 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  nothing_to_review: '리뷰할 변경이 없어 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  approval_history: '승인이 필요했던 작업이라 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  linked_task: '수정·복구 작업이라 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  not_ok: '검사 결과가 통과가 아니라 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  size_unknown: '변경 크기를 읽지 못해 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  check_failed: '검사를 끝내지 못해 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  unsupported: '자동 병합 기능이 연결되어 있지 않아 병합하지 않았습니다. 병합 요청을 직접 병합하세요.',
  not_open: '병합 요청이 열려 있지 않아 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  draft: '병합 요청이 초안 상태라 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  sha_mismatch: '검사한 뒤 내용이 바뀌어 자동 병합하지 않았습니다.' + AUTO_MERGE_ACT,
  not_mergeable: '병합할 수 없는 상태(충돌 등)라 자동 병합이 되지 않았습니다. 해결한 뒤 병합 요청을 직접 병합하세요.',
  forbidden: '병합 권한이 없어 자동 병합하지 않았습니다. 병합 요청을 직접 병합하세요.',
  api_error: '서버가 오류를 돌려줘 자동 병합하지 못했습니다.' + AUTO_MERGE_ACT,
  unknown: '병합이 되었는지 확인하지 못했습니다.' + AUTO_MERGE_ACT,
  internal_error: '내부 오류로 자동 병합하지 못했습니다.' + AUTO_MERGE_ACT,
};
export const AUTO_MERGE_CODE = /^[a-z_]{1,32}$/;
// autoMergeText: the sentence for a recorded code, '' for a code of the wrong shape, an empty one or "merged" (nothing
// to explain), and a plain "reason code" sentence for a well-formed code this screen has no words for yet.
export function autoMergeText(code) {
  if (typeof code !== 'string' || !AUTO_MERGE_CODE.test(code) || code === 'merged') return '';
  if (Object.prototype.hasOwnProperty.call(AUTO_MERGE_WHY, code)) return AUTO_MERGE_WHY[code];
  return '자동 병합이 되지 않았습니다(사유 코드 ' + code + '). 병합 요청을 직접 병합하세요.';
}
