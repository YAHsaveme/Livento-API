package claimsafety

import (
	"reflect"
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
		{"Mua 2 tặng 1", ""},
		{"Giá 2.000.000.000 đồng cho lô hàng", ""},
		{"Mã vạch 0893456789012345", ""},
		{"Khuyến mãi tới 01.12.2026 10 giờ", ""},
		{"Pin 1800 mAh, giá 19000000đ", ""},
		{"Giảm 100% phí ship cho đơn từ 300k", ""},
		{"Hàng lớn, đeo vừa tay, các size đủ", ""},
		{"Giảm 50% hôm nay", ""},
		{"Hàng chính hãng.Shop uy tín", ""},
		{"Áo thun.Co giãn 4 chiều", ""},
		{"ao thun.co gian", ""},
		{"Giao nhanh.Shop cam kết", ""},
		{"Giao nhanh.Link đặt ở bên dưới", ""},
		{"Áo thun.Co\u0301 giãn 4 chiều", ""},
		{"Thử lại.Apple chưa mở", ""},
		{"Size L rộng đủ mà", ""},
		{"đủ mã size", ""},
		{"Dư mà vẫn đẹp", ""},
		{"Giấm 100% lên men tự nhiên", ""},
		{"Liên hệ 0912345678 để đặt", MsgContact},
		{"Gọi 0912 345 678", MsgContact},
		{"Gọi 0912.345.678 nhé", MsgContact},
		{"Hotline 024-3123-4567", MsgContact},
		{"Hotline (028) 3822.1234", MsgContact},
		{"Gọi +84 912 345 678", MsgContact},
		{"Gọi (+84)912345678", MsgContact},
		{"Gọi +84 (0)912 345 678", MsgContact},
		{"Goi +84.24.3123.4567", MsgContact},
		{"Goi 0 9 1 2 3 4 5 6 7 8", MsgContact},
		{"Gọi 0912345678 12 tháng", MsgContact},
		{"Tổng đài 1900 1234", MsgContact},
		{"Tong dai 19001234", MsgContact},
		{"Xem thêm tại https://shop.example/abc", MsgContact},
		{"Vào www.abc.xyz đặt hàng", MsgContact},
		{"Đặt ở shopabc.com.vn nhé", MsgContact},
		{"Đặt ở shopabc.com nhé", MsgContact},
		{"shopabc.com", MsgContact},
		{"Vào abc.com.vn", MsgContact},
		{"Vào tiki.vn", MsgContact},
		{"bit.ly/x", MsgContact},
		{"Vào Bit.Ly/xyz", MsgContact},
		{"Vào bit.ly", ""},
		{"Vào abc.shop", ""},
		{"Vào Abc.Shop:443", MsgContact},
		{"Vào Abc.Co.Uk", MsgContact},
		{"shopabc.co.uk", MsgContact},
		{"Vào https://Abc.Shop", MsgContact},
		{"Vào www.Abc.Shop", MsgContact},
		{"Mua tại LIVENTO.VN", MsgContact},
		{"Xem shop.example.store/don", MsgContact},
		{"Hàng này đéo tốt", MsgProfanity},
		{"ĐỤ MÁ!", MsgProfanity},
		{"Thật là đù má", MsgProfanity},
		{"Thật là đụ mẹ", MsgProfanity},
		{"Thật là đù mẹ", MsgProfanity},
		{"vcl rẻ quá", MsgProfanity},
		{"dit me hang dep", MsgProfanity},
		{"This is fucking good", MsgProfanity},
		{"Giảm 100% hôm nay", MsgDiscount},
		{"Gia\u0309m 100% hôm nay", MsgDiscount},
		{"giam gia 150 % luon", MsgDiscount},
		{"Giảm đến 100,5%", MsgDiscount},
		{"Mức chiết khấu: 100%", MsgDiscount},
		{"100% off today", MsgDiscount},
		{"Giấm 100% off hôm nay", MsgDiscount},
		{"Giảm 100% và miễn phí vận chuyển", MsgDiscount},
		{"Giấm 100% lên men, giảm 100% hôm nay", MsgDiscount},
		{"Giảm 100% phí ship, giảm giá 100% cho sản phẩm", MsgDiscount},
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
		{"Mua 2 tặng 1", []string{}},
		{"Sản phẩm chứa vitamin C", []string{}},
		{"Chưa mở hộp, còn mới", []string{}},
		{"Chưa hết hàng", []string{}},
		{"Giúp điều trị mụn", []string{"điều trị"}},
		{"giup dieu tri mun", []string{"dieu tri"}},
		{"Chữa đau lưng", []string{"Chữa đau"}},
		{"chua dau lung", []string{"chua dau"}},
		{"Khỏi bệnh sau 7 ngày", []string{"Khỏi bệnh"}},
		{"Trị dứt điểm nấm", []string{"Trị dứt điểm"}},
		{"Ngăn ngừa ung thư", []string{"Ngăn ngừa ung thư"}},
		{"Chất liệu 100% cotton", []string{}},
		{"100% vải cotton", []string{}},
		{"100% chat lieu cotton", []string{}},
		{"100% chất cotton", []string{}},
		{"100% làm từ cotton", []string{}},
		{"100% bằng cotton", []string{}},
		{"100% sợi cotton", []string{}},
		{"100% nguyên liệu cotton", []string{}},
		{"Chất liệu 100% từ sợi tơ tằm", []string{}},
		{"Giảm 100% phí ship cho đơn từ 300k", []string{}},
		{"Hỗ trợ 100% vận chuyển", []string{}},
		{"Hỗ trợ 100% giao hàng", []string{}},
		{"Hỗ trợ 100% ship", []string{}},
		{"Hiệu quả 100%", []string{"100%"}},
		{"Hoàn tiền 100%", []string{"100%"}},
		{"Hoàn tiền 100% cho áo cotton", []string{"100%"}},
		{"100% khỏi", []string{"100%"}},
		{"100% khỏi ngứa da", []string{"100%"}},
		{"100% nguyên chất", []string{"100%"}},
		{"100% nguyên chất cotton", []string{"100%"}},
		{"100% mềm như cotton", []string{"100%"}},
		{"100% mềm như da bò", []string{"100%"}},
		{"100% da", []string{"100%"}},
		{"100% trắng da", []string{"100%"}},
		{"100% mịn da", []string{"100%"}},
		{"100% không hại da", []string{"100%"}},
		{"100% an toàn cho da", []string{"100%"}},
		{"Giấm 100% lên men tự nhiên", []string{"100%"}},
		{"100% đã kiểm tra", []string{"100%"}},
		{"Độ tinh khiết 99,100%", []string{}},
		{"Cam kết chính hãng, tốt nhất thị trường", []string{"Cam kết", "tốt nhất"}},
		{"Rẻ nhất, số 1 Việt Nam, duy nhất", []string{"Rẻ nhất", "số 1", "duy nhất"}},
		{"re nhat va tuyet doi an toan", []string{"re nhat", "tuyet doi"}},
	}
	for _, material := range []string{
		"cotton", "len", "lụa", "lua", "da thật", "da bò", "da cừu", "da dê", "da lộn", "da PU", "da tổng hợp", "da tong hop",
		"nhôm", "gỗ", "go", "inox", "thép", "bạc", "vàng",
		"polyester", "nylon", "linen", "lanh", "cao su", "nhựa", "thủy tinh", "thuỷ tinh", "sứ", "tơ tằm", "organic",
	} {
		if got := RiskyPhrases("100% " + material); len(got) != 0 {
			t.Errorf("100%% %s requires confirmation: %q", material, got)
		}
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

func TestClean(t *testing.T) {
	cases := []struct {
		in   string
		want string
	}{
		{"<b>Áo</b> đẹp 😍🔥", "Áo đẹp"},
		{"Giá &lt; 200k &amp; bền", "Giá < 200k & bền"},
		{"Size <38 và >42", "Size <38 và >42"},
		{"Size <M>, <XL> và <S>", "Size <M>, <XL> và <S>"},
		{"Size &lt;S&gt;", "Size <S>"},
		{"<STRONG>Áo</STRONG> <s>cũ</s><BR/>Size <XL>", "Áo cũ Size <XL>"},
		{"<S class='old'>Áo cũ</S> và áo mới", "Áo cũ và áo mới"},
		{"<custom-tag data-size='M'>Áo</custom-tag><custom-tag/>", "Áo"},
		{"⭐️ Hàng chính hãng ✅", "Hàng chính hãng"},
		{"Nhiệt độ 40°C, dung tích 1,5L.", "Nhiệt độ 40°C, dung tích 1,5L."},
		{"<p data-note='x > y'>Áo</p><!-- ẩn -->đẹp 1️⃣ 👩‍💻.", "Áo đẹp ."},
		{"Size 38–42 → vừa chân.", "Size 38–42 → vừa chân."},
	}
	for _, c := range cases {
		if got, ok := Clean(c.in); !ok || got != c.want {
			t.Errorf("Clean(%q) = %q, %t; want %q", c.in, got, ok, c.want)
		}
	}
	text, ok := Clean("Xem ht<b>tps</b>://shop.example.")
	if !ok || Refusal(text) != MsgContact {
		t.Fatalf("cleaned URL was allowed: %q", text)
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
		{"Giá gốc 250k còn 199k", []int64{250000, 199000}},
		{"Giá bán ưu đãi: 199 nghìn", []int64{199000}},
		{"199.000 đồng", []int64{199000}},
		{"199000 VNĐ", []int64{199000}},
		{"199000đ.", []int64{199000}},
		{"199k VND", []int64{199000}},
		{"199kđ", []int64{199000}},
		{"150000đ,199000đ", []int64{150000, 199000}},
		{"Balo 2 ngăn", nil},
		{"2024 đóng gói", nil},
		{"Giả sử 199k", nil},
		{"Giá 199kg", nil},
		{"Freeship đơn từ 300k", nil},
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
	for _, text := range []string{
		"Giá 199k", "Giá gốc 250k còn 199k", "Giá 199k còn 150k",
		"Bảo hành 12 tháng", "Balo 2 ngăn", "2024 đóng gói", "Freeship đơn từ 300k",
	} {
		if w := PriceWarning(text, 199000); w != "" {
			t.Errorf("PriceWarning(%q) = %q, want none", text, w)
		}
	}
	if w := PriceWarning("Giá gốc 250k còn 150k", 199000); w == "" {
		t.Error("all prices differed from the catalog price")
	}
	if w := PriceWarning("Giá chỉ 150k", 0); w == "" {
		t.Error("a known zero price must be compared")
	}
}
