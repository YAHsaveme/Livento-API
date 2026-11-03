package usecase

import (
	"testing"

	"github.com/livento/livento/cmd/ai-connector-service/internal/domain"
)

// Golden table for the "chốt qua comment" parser. Codes: A01, A010, B02 accept; N00 is switched off (out of stock).
func TestOrderCommentParserGolden(t *testing.T) {
	codes := map[string]bool{"A01": true, "A010": true, "B02": true, "N00": false}
	const (
		rec = domain.OrderIntentRecorded
		inf = domain.OrderIntentNeedsInfo
		rev = domain.OrderIntentNeedsReview
		ign = domain.OrderIntentIgnored
		no  = domain.OrderIntentStatus("") // not considered: nothing stored
	)
	cases := []struct {
		text   string
		status domain.OrderIntentStatus
		code   string
		qty    int
		reason string
	}{
		// Basic form, with and without diacritics, quantity default 1.
		{"chốt A01", rec, "A01", 1, ""},
		{"Chốt A01 2", rec, "A01", 2, ""},
		{"chot a01 3", rec, "A01", 3, ""},
		{"CHỐT A01 10", rec, "A01", 10, ""},
		{"chốt a01", rec, "A01", 1, ""},
		{"Chốt Đơn A01 2", rec, "A01", 2, ""},
		{"chốt đơn A01", rec, "A01", 1, ""},
		{"chot don a01 2 nhe", rec, "A01", 2, ""},
		{"Chốt mã A01 2", rec, "A01", 2, ""},
		{"ＣＨỐＴ Ａ０１ ２", rec, "A01", 2, ""},
		{"chốt\tA01\n2", rec, "A01", 2, ""},
		{"chot   A01    2", rec, "A01", 2, ""},
		{"Chốt A01, 2", rec, "A01", 2, ""},
		{"chốt A01.", rec, "A01", 1, ""},
		{"chốt A01 2!", rec, "A01", 2, ""},
		{"chốt: A01", rec, "A01", 1, ""},
		{"Chốt A01 nha shop", rec, "A01", 1, ""},
		{"chốt A01 2 3", rec, "A01", 2, ""},
		// Greetings and pronouns (at most one of each).
		{"shop ơi chốt A01 2", rec, "A01", 2, ""},
		{"Chào shop, chốt A01", rec, "A01", 1, ""},
		{"shop oi em chot B02 1", rec, "B02", 1, ""},
		{"em chốt A01", rec, "A01", 1, ""},
		{"e chốt A01", rec, "A01", 1, ""},
		{"mình chốt đơn A01 2", rec, "A01", 2, ""},
		{"shop ơi chốt đơn B02 2", rec, "B02", 2, ""},
		{"chào shop em chốt A01 1", rec, "A01", 1, ""},
		{"dạ chốt A01 2", rec, "A01", 2, ""},
		{"vâng em chốt A01", rec, "A01", 1, ""},
		{"chị chốt B02", rec, "B02", 1, ""},
		{"chị ơi chốt A01", rec, "A01", 1, ""},
		{"anh chốt A01 3", rec, "A01", 3, ""},
		{"tui chốt A01", rec, "A01", 1, ""},
		{"tôi chốt A01", rec, "A01", 1, ""},
		{"cho em chốt A01 2", rec, "A01", 2, ""},
		{"dạ cho mình chốt đơn B02", rec, "B02", 1, ""},
		{"dạ vâng chốt A01", no, "", 0, ""},
		{"cho em mình chốt A01", no, "", 0, ""},
		{"shop shop chốt A01", no, "", 0, ""},
		{"em mình chốt A01", no, "", 0, ""},
		// Whole-token code match, no fuzzy.
		{"chốt A010", rec, "A010", 1, ""},
		{"chốt A010 2", rec, "A010", 2, ""},
		{"chốt A0100", ign, "", 0, "unknown_code"},
		{"chốt Z99", ign, "", 0, "unknown_code"},
		{"chốt N00", ign, "", 0, "not_accepting"},
		{"chốt A01 B02", ign, "", 0, "multiple_codes"},
		{"chốt A01 A010", ign, "", 0, "multiple_codes"},
		// Quantity is only the number right after the code.
		{"chốt A01 11", rev, "A01", 0, "quantity_out_of_range"},
		{"chốt A01 999", rev, "A01", 0, "quantity_out_of_range"},
		{"chốt A01 38", rev, "A01", 0, "quantity_out_of_range"},
		{"chốt A01 1000", rev, "A01", 0, "quantity_invalid"},
		{"chốt A01 0005", rev, "A01", 0, "quantity_invalid"},
		{"chốt A01 0", rev, "A01", 0, "quantity_invalid"},
		{"chốt A01 -1", rev, "A01", 0, "quantity_invalid"},
		{"chốt A01 2.5", rev, "A01", 0, "quantity_invalid"},
		{"chốt A01 1,5", rev, "A01", 0, "quantity_invalid"},
		{"chốt A01 02", rec, "A01", 2, ""},
		{"chốt A01 x2", rec, "A01", 2, ""},
		{"chốt A01 3c", rec, "A01", 3, ""},
		{"chốt A01 2 cái màu đỏ", rec, "A01", 2, ""},
		// Numbers in size or price are not a quantity.
		{"chốt A01 size 38", rec, "A01", 1, ""},
		{"chốt A01 2 size 38", rec, "A01", 2, ""},
		{"chốt A01 150k", rec, "A01", 1, ""},
		{"chốt A01 giá 250000", rec, "A01", 1, ""},
		// Missing code.
		{"chốt", inf, "", 0, "missing_code"},
		{"chốt đơn", inf, "", 0, "missing_code"},
		{"chốt 2 áo", inf, "", 0, "missing_code"},
		{"chốt hàng", inf, "", 0, "missing_code"},
		// Never counted.
		{"chốt A01?", ign, "", 0, "question"},
		{"chốt A01 được không ạ ?", ign, "", 0, "question"},
		{"chốt A01 bao nhiêu", ign, "", 0, "question"},
		{"chốt A01 giá sao", ign, "", 0, "question"},
		{"chốt A01 mấy cái", ign, "", 0, "question"},
		{"chốt A01 ship đâu", ign, "", 0, "question"},
		{"chốt A01 thế nào", ign, "", 0, "question"},
		{"chốt A01 dầu gội", rec, "A01", 1, ""},
		{"chốt A01 không", ign, "", 0, "negation"},
		{"chốt A01 ko shop", ign, "", 0, "negation"},
		{"chốt A01 chưa shop", ign, "", 0, "negation"},
		{"chốt lại giá A01", ign, "", 0, "not_order_phrase"},
		{"chốt lịch live", ign, "", 0, "not_order_phrase"},
		{"chốt sổ", ign, "", 0, "not_order_phrase"},
		{"chốt hạ giá A01", ign, "", 0, "not_order_phrase"},
		{"chốt A01 hủy", ign, "", 0, "cancel"},
		{"chốt A01 huỷ nha", ign, "", 0, "cancel"},
		{"chot a01 huy don", ign, "", 0, "cancel"},
		{"chốt A01 Huy", rec, "A01", 1, ""},
		{"chốt A01 giao thứ 6", rec, "A01", 1, ""},
		{"chốt A01 2 đưa em nhé", rec, "A01", 2, ""},
		{"chốt A01 đổi size M", ign, "", 0, "change"},
		{"chốt A01 đổi màu", ign, "", 0, "change"},
		{"chốt A01 1 đôi", rec, "A01", 1, ""},
		{"chốt A01 đùa thôi", ign, "", 0, "joke_or_test"},
		{"chot test A01", ign, "", 0, "joke_or_test"},
		{"chốt A01 thử", ign, "", 0, "joke_or_test"},
		{"chốt “A01”", ign, "", 0, "quoted"},
		{`chốt A01 "2"`, ign, "", 0, "quoted"},
		{"chốt vd A01", ign, "", 0, "quoted"},
		{"chốt A01 2 chốt B02 1", ign, "", 0, "multiple_chot"},
		{"chốt A01 chốt", ign, "", 0, "multiple_chot"},
		// Private details: never stored, sent to review.
		{"chốt A01 0912345678", rev, "A01", 0, "private_details"},
		{"chốt A01 2 sđt 0912 345 678", rev, "A01", 0, "private_details"},
		{"chốt A01 +84 912 345 678", rev, "A01", 0, "private_details"},
		{"chốt A01 mail abc@gmail.com", rev, "A01", 0, "private_details"},
		{"chốt A01 xem https://x.vn/a", rev, "A01", 0, "private_details"},
		{"chốt A01 www.abc.com", rev, "A01", 0, "private_details"},
		{"chốt 0912345678", rev, "", 0, "private_details"},
		// Not the closing form at all: buying words alone never count.
		{"lấy A01", no, "", 0, ""},
		{"mua A01 2", no, "", 0, ""},
		{"đặt A01", no, "", 0, ""},
		{"A01 chốt", no, "", 0, ""},
		{"ai chốt chưa", no, "", 0, ""},
		{"hủy chốt A01", no, "", 0, ""},
		{"đùa thôi chốt A01", no, "", 0, ""},
		{"đừng chốt A01", no, "", 0, ""},
		{"shop oi dung chot A01", no, "", 0, ""},
		{`"chốt A01 2"`, no, "", 0, ""},
		{"chotA01", no, "", 0, ""},
		{"A01 2 nha", no, "", 0, ""},
		{"", no, "", 0, ""},
	}
	if len(cases) < 60 {
		t.Fatalf("golden table must hold at least 60 cases, has %d", len(cases))
	}
	for _, c := range cases {
		got := ParseOrderComment(c.text, codes)
		if got.Considered != (c.status != no) || got.Status != c.status || got.Code != c.code || got.Quantity != c.qty || got.Reason != c.reason {
			t.Errorf("%q: got %+v, want status=%q code=%q qty=%d reason=%q", c.text, got, c.status, c.code, c.qty, c.reason)
		}
	}
}

func TestOrderTextNormalization(t *testing.T) {
	if got := normalizeOrderText("  Chốt   ĐƠN  Ａ01 "); got != "chot don a01" {
		t.Fatalf("normalize: %q", got)
	}
}
