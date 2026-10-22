package domain

import (
	"errors"
	"github.com/livento/livento/pkg/admincommand"
	"strings"
	"testing"
	"time"
)

const supportID = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"

func validSupportCreate() SupportCommand {
	return SupportCommand{Action: "create", RequesterID: supportID, InquiryID: supportID, Category: "support", Priority: "normal", Title: "Checkout issue", Summary: "Customer requested assistance", Purpose: "support_request"}
}
func TestM4Lifecycle(t *testing.T) {
	now := time.Now().UTC()
	in := validSupportCreate()
	c, err := NewSupportCase(supportID, in, now)
	if err != nil || c.Version != 1 || c.Status != "new" || c.InquiryID != supportID {
		t.Fatalf("create: %+v %v", c, err)
	}
	states := []string{"new", "open", "pending", "resolved", "closed"}
	for i, from := range states {
		for j, to := range states {
			base := c
			base.Status = from
			if i >= 3 {
				base.ResolvedAt = &now
				base.ResolutionCode = "solved"
				base.ResolutionSummary = "Issue addressed"
			}
			cmd := SupportCommand{Action: "status", Status: to, ExpectedVersion: ptrVersion(base.Version), Purpose: "support_request"}
			if to == "resolved" {
				cmd.ResolutionCode = "solved"
				cmd.ResolutionSummary = "Issue addressed"
			}
			next, e := base.Apply(cmd, now.Add(time.Second))
			if j == i+1 {
				if e != nil || next.Version != base.Version+1 {
					t.Fatalf("%s -> %s: %v", from, to, e)
				}
				if j >= 3 && next.ResolvedAt == nil {
					t.Fatal("missing resolution time")
				}
			} else if e == nil {
				t.Fatalf("illegal %s -> %s", from, to)
			}
		}
	}
	stale := SupportCommand{Action: "priority", Priority: "high", ExpectedVersion: ptrVersion(0), Purpose: "support_request"}
	if _, e := c.Apply(stale, now); !errors.Is(e, admincommand.ErrConflict) {
		t.Fatal("stale version accepted")
	}
	for _, bad := range []string{"", "bogus", "HIGH"} {
		p := in
		p.Priority = bad
		if _, e := NewSupportCase(supportID, p, now); e == nil {
			t.Fatal("priority enum")
		}
	}
	for _, bad := range []string{"", strings.Repeat("a", 161), "<script>private</script>", "x\x00y", "x\ny"} {
		p := in
		p.Title = bad
		if _, e := NewSupportCase(supportID, p, now); e == nil {
			t.Fatal("unsafe title accepted")
		}
	}
	c.Status = "pending"
	for _, s := range []string{"", strings.Repeat("x", 1001), "<b>x</b>"} {
		if _, e := c.Apply(SupportCommand{Action: "status", Status: "resolved", ExpectedVersion: ptrVersion(1), ResolutionCode: "solved", ResolutionSummary: s, Purpose: "support_request"}, now); e == nil {
			t.Fatal("unbounded/missing resolution")
		}
	}
}
func ptrVersion(v int64) *int64 { return &v }

func TestM4MetadataPrivacyAndTerminalMutations(t *testing.T) {
	for _, value := range []string{"private@example.test", "Call +84901234567", "password=private", "Bearer private", "api_key=private", "access_token=private", "-----BEGIN PRIVATE KEY-----", "invisible\u200bcontent"} {
		for _, field := range []string{"title", "summary", "context", "resolution"} {
			in := validSupportCreate()
			switch field {
			case "title":
				in.Title = value
			case "summary":
				in.Summary = value
			case "context":
				in.InternalContext = value
			case "resolution":
				in = SupportCommand{Action: "status", Status: "resolved", ExpectedVersion: ptrVersion(1), ResolutionCode: "solved", ResolutionSummary: value, Purpose: "support_request"}
			}
			if in.Validate() == nil {
				t.Errorf("unsafe metadata accepted in %s", field)
			}
		}
	}
	now := time.Now().UTC()
	c, e := NewSupportCase(supportID, validSupportCreate(), now)
	if e != nil {
		t.Fatal(e)
	}
	c.Status = "closed"
	for _, in := range []SupportCommand{{Action: "priority", Priority: "urgent"}, {Action: "assign", Assignee: supportID}, {Action: "link", FeedbackID: supportID}, {Action: "status", Status: "open"}} {
		in.ExpectedVersion = ptrVersion(c.Version)
		in.Purpose = "support_request"
		if _, e := c.Apply(in, now); !errors.Is(e, admincommand.ErrConflict) {
			t.Fatal("closed case mutated")
		}
	}
}
