package broker

import "testing"

func TestPostedWarnsCountsOnlyWarnRemarkLines(t *testing.T) {
	body := "<!-- m -->\n제목\n설명\n\n요약\n\n" +
		"- 참고 `a.go`: 내용\n  - 근거: `x`\n" +
		"- 주의 `b.go`: 내용\n  - 근거: `y`\n" +
		"- 주의 `c.go`: 내용\n  - 근거: `- 주의 `z`\n" +
		"  - 주의 `d.go`: 들여쓴 줄은 세지 않는다\n"
	if got := postedWarns(body); got != 2 {
		t.Fatalf("warns %d, want 2", got)
	}
	if postedWarns("- 특별히 지적할 점을 찾지 못했습니다.\n") != 0 || postedWarns("") != 0 {
		t.Fatal("a clean comment has 0 warns")
	}
}
