package claimsafety

import (
	"reflect"
	"strings"
	"testing"
)

func TestRefusal(t *testing.T) {
	cases := []struct {
		text string
		want string
	}{
		{"Size 38-42", ""},
		{"Giá 199.000đ", ""},
		{"Bảo hành 12 tháng", ""},
		{"Giá 2.000.000.000 đồng cho lô hàng", ""},
		{"Mã vạch 0893456789012345", ""},
		{"Khuyến mãi tới 01.12.2026 10 giờ", ""},
		{"Pin 1800 mAh, giá 19000000đ", ""},
		{"Giảm 100% phí ship cho đơn từ 300k", ""},
		{"Hàng lớn, đeo vừa tay, các size đủ", ""},
		{"Giảm 50% hôm nay", ""},
		{"Hàng chính hãng.Shop uy tín", ""},
		{"Liên hệ 0912345678 để đặt", MsgContact},
		{"Gọi 0912 345 678", MsgContact},
		{"Gọi 0912.345.678 nhé", MsgContact},
		{"Hotline 024-3123-4567", MsgContact},
		{"Gọi +84 912 345 678", MsgContact},
		{"Gọi (+84)912345678", MsgContact},
		{"Gọi 0912345678 12 tháng", MsgContact},
		{"Tổng đài 1900 1234", MsgContact},
		{"Xem thêm tại https://shop.example/abc", MsgContact},
		{"Vào www.abc.xyz đặt hàng", MsgContact},
		{"Đặt ở shopabc.com.vn nhé", MsgContact},
		{"Mua tại LIVENTO.VN", MsgContact},
		{"Hàng này đéo tốt", MsgProfanity},
		{"vcl rẻ quá", MsgProfanity},
		{"dit me hang dep", MsgProfanity},
		{"This is fucking good", MsgProfanity},
		{"Giảm 100% hôm nay", MsgDiscount},
		{"giam gia 150 % luon", MsgDiscount},
	}
	for _, c := range cases {
		if got := Refusal(c.text); got != c.want {
			t.Errorf("Refusal(%q) = %q, want %q", c.text, got, c.want)
		}
	}
}

func TestRiskyPhrases(t *testing.T) {
	cases := []struct {
		text string
		want []string
	}{
		{"Size 38-42", []string{}},
		{"Giá 199.000đ", []string{}},
		{"Bảo hành 12 tháng", []string{}},
		{"Sản phẩm chứa vitamin C", []string{}},
		{"Chưa mở hộp, còn mới", []string{}},
		{"Giúp điều trị mụn", []string{"điều trị"}},
		{"giup dieu tri mun", []string{"dieu tri"}},
		{"Chữa đau lưng", []string{"Chữa"}},
		{"Khỏi bệnh sau 7 ngày", []string{"Khỏi bệnh"}},
		{"Trị dứt điểm nấm", []string{"Trị dứt"}},
		{"Ngăn ngừa ung thư", []string{"Ngăn ngừa ung thư"}},
		{"Chất liệu 100% cotton", []string{"100%"}},
		{"Cam kết chính hãng, tốt nhất thị trường", []string{"Cam kết", "tốt nhất"}},
		{"Rẻ nhất, số 1 Việt Nam, duy nhất", []string{"Rẻ nhất", "số 1", "duy nhất"}},
		{"re nhat va tuyet doi an toan", []string{"re nhat", "tuyet doi"}},
	}
	for _, c := range cases {
		if got := RiskyPhrases(c.text); !reflect.DeepEqual(got, c.want) {
			t.Errorf("RiskyPhrases(%q) = %q, want %q", c.text, got, c.want)
		}
	}
	if got := RiskMessage([]string{"a", "b"}); got != "Thông tin này có câu dễ bị coi là quảng cáo quá mức: «a», «b». Bạn chắc chắn thông tin này đúng?" {
		t.Errorf("RiskMessage = %q", got)
	}
}

func TestStripMarkup(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"<b>Áo</b> đẹp 😍🔥", "Áo đẹp"},
		{"Giá &lt; 200k &amp; bền", "Giá < 200k & bền"},
		{"Size <38 và >42", "Size <38 và >42"},
		{"⭐️ Hàng chính hãng ✅", "Hàng chính hãng"},
		{"Nhiệt độ 40°C, dung tích 1,5L.", "Nhiệt độ 40°C, dung tích 1,5L."},
	}
	for _, c := range cases {
		if got := strings.Join(strings.Fields(StripMarkup(c.in)), " "); got != c.want {
			t.Errorf("StripMarkup(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestPrices(t *testing.T) {
	cases := []struct {
		in   string
		want []int64
	}{
		{"Giá 150.000đ", []int64{150000}},
		{"Chỉ 99.000 VND", []int64{99000}},
		{"Còn 150k thôi", []int64{150000}},
		{"Giá 1tr2", []int64{1200000}},
		{"Giá 1,5 triệu", []int64{1500000}},
		{"Giá 2 triệu", []int64{2000000}},
		{"Size 38-42, bảo hành 12 tháng", nil},
		{"5 trăm cái", nil},
	}
	for _, c := range cases {
		if got := Prices(c.in); !reflect.DeepEqual(got, c.want) {
			t.Errorf("Prices(%q) = %v, want %v", c.in, got, c.want)
		}
	}
	if w := PriceWarning("Giá chỉ 150k", 199000); w != "Giá trong ý «Giá chỉ 150k» khác giá bán đã nhập (199.000 đ)." {
		t.Errorf("PriceWarning = %q", w)
	}
	for _, text := range []string{"Từ 250k còn 199k", "Bảo hành 12 tháng"} {
		if w := PriceWarning(text, 199000); w != "" {
			t.Errorf("PriceWarning(%q) = %q, want none", text, w)
		}
	}
	if w := PriceWarning("Giá chỉ 150k", 0); w != "" {
		t.Errorf("unknown price warned: %q", w)
	}
}
