//go:build cgo

package main

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
)

const researchHandoff = "Goal: understand how the synthetic archive service carries context between clients. " +
	"Completed: mapped request ownership, native history boundaries, message ordering, response lifecycle, and memory use from source files. " +
	"Remaining: outline the open questions for the next reader and document assumptions about deployment."

const architectureNotes = " The design keeps immutable records beside a native tail and gives each consumer enough context to resume safely. " +
	"Request handlers own parsing and cancellation while a shared engine produces archive messages from complete local histories. " +
	"Tool calls retain their associated results across archive boundaries, and routing remains a separate concern owned by the host. " +
	"The handoff should explain ownership, limitations, component relationships, unresolved questions, and the rationale for each choice. "

func TestHandoffAcceptsReadOnlyVerificationTerms(t *testing.T) {
	for _, term := range []string{
		"test", "validation", "验证", "evidence", "结果", "verified", "verification", "check", "finding", "conclusion", "decision", "audit",
		"核对", "核查", "核验", "结论", "发现", "审查",
	} {
		t.Run(term, func(t *testing.T) {
			if issue := handoffIssue(researchHandoff + " " + term); issue != "" {
				t.Fatalf("read-only handoff rejected: %s", issue)
			}
		})
	}
}

func TestHandoffSubstantiveCoreContinuity(t *testing.T) {
	for _, text := range []string{
		researchHandoff + architectureNotes,
		"目标：梳理合成项目的消息归档机制与组件责任。完成：阅读请求处理、工具调用、流式响应和内存管理代码。下一步：整理尚未解决的问题并交给后续维护者。" +
			strings.Repeat("归档模块负责稳定历史前缀，客户端保留完整本地会话，宿主根据鉴权选择上游。原生消息与工具结果应保持正确时序，参数含义和部署假设需要在交接材料中说明。", 9),
	} {
		if issue := handoffIssue(text); issue != "" {
			t.Fatalf("substantive architecture handoff rejected: %s", issue)
		}
		body, err := json.Marshal(map[string]any{"status": "completed", "output": []any{messageFixture(text)}})
		if err != nil {
			t.Fatal(err)
		}
		if _, issue := checkResponse(body); issue != "" {
			t.Fatalf("JSON architecture handoff rejected: %s", issue)
		}
		var stream compactStream
		stream.consume(t.Context(), guardLine(map[string]string{"type": "response.output_text.delta", "delta": text}))
		out := stream.consume(t.Context(), completeFixture(messageFixture(text)))
		if out.DropChunk || !bytes.Contains(out.Body, []byte("response.output_item.done")) || bytes.Contains(out.Body, []byte("invalid_compaction_summary")) {
			t.Fatal("SSE architecture handoff rejected")
		}
	}
}

func TestHandoffCoreFallbackVisibleBoundary(t *testing.T) {
	visible := len(strings.ReplaceAll(researchHandoff, " ", ""))
	for _, size := range []int{599, 600} {
		text := researchHandoff + strings.Repeat("x", size-visible)
		want := "missing_section"
		if size == 600 {
			want = ""
		}
		if issue := handoffIssue(text); issue != want {
			t.Fatalf("visible=%d issue=%q, want %q", size, issue, want)
		}
		if issue := handoffIssue(text + strings.Repeat(" \n\u200b", 50)); issue != want {
			t.Fatalf("whitespace or invisible characters changed the visible threshold: %q", issue)
		}
	}
}

func TestHandoffStillRejectsIncompleteAndMalformedSummaries(t *testing.T) {
	for _, tc := range []struct{ name, text, want string }{
		{"status line", statusSentence, "short_or_empty"},
		{"invisible", strings.Repeat(" \u200b\n", 1000), "short_or_empty"},
		{"repetitive", strings.Repeat("Goal completed remaining evidence ", 40), "repetitive"},
		{"brief missing verification", researchHandoff, "missing_section"},
		{"missing goal", strings.ReplaceAll(researchHandoff, "Goal:", "Scope:") + architectureNotes + " Evidence gathered.", "missing_section"},
		{"missing completed", strings.ReplaceAll(researchHandoff, "Completed:", "Mapped:") + architectureNotes + " Evidence gathered.", "missing_section"},
		{"missing remaining", strings.ReplaceAll(strings.ReplaceAll(researchHandoff, "Remaining:", "Open:"), "next reader", "reader") + architectureNotes + " Evidence gathered.", "missing_section"},
		{"over limit", strings.Repeat("x", maxHandoffBytes+1), "text_limit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if issue := handoffIssue(tc.text); issue != tc.want {
				t.Fatalf("issue=%q, want %q", issue, tc.want)
			}
		})
	}
}
