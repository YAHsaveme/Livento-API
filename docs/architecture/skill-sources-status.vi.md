# Nguồn skill và trạng thái cài đặt — 12/09/2026

Kết quả bổ sung **21/09/2026**: đã cài 5 skill tĩnh, cập nhật 3 SKILL.md ECC, kiểm tra 542 hash file sau cài. [Danh mục 32 repository và quyết định](skill-source-review-2026-09-21.vi.md) ghi commit, phạm vi cập nhật, backup, runtime chưa cài và ranh giới automation. Các bản ghi cũ bên dưới được giữ nguyên cho provenance.

Cập nhật rà soát **21/09**: ECC và open-kritt có commit mới; năm repository còn lại trong danh sách cũ giữ nguyên, gồm MiroFish. Kiểm tra 481 file trong ba manifest đều khớp trước đợt cập nhật tiếp theo. Xem [hồ sơ 21/09](source-review-2026-09-21.vi.md) và [bằng chứng JSON](source-reviews/2026-09-21/skill-sources.json). Các dòng “đã cài” bên dưới là lịch sử cài đặt, không phải bản mới nhất của mọi upstream. Lịch hằng tuần hiện ưu tiên Facebook, chỉ đọc và đề xuất với thư viện skill.

Cập nhật rà soát 14/09: sáu head nguồn dưới đây và npm autoskills 0.3.6 vẫn trùng baseline. Đã thêm skill cục bộ `mirofish` và nguồn kiểm tra định kỳ; xem [hồ sơ nguồn 14/09](source-review-2026-09-14.vi.md). MiroFish upstream không chứa SKILL.md; skill cục bộ không phải runtime hay gói skill chính chủ.

Phạm vi là thư viện công cụ của Codex; không đưa framework tự học vào runtime Livento và không chỉnh sửa ai-livestream-commerce-vn.

| Nguồn | Phiên bản đã xác minh | Kết quả |
|---|---|---|
| affaan-m/ECC | 8321021c54d670126ce3b2969d5deb880b4b0c2a | 292 skill canonical; cập nhật eval-harness/unified-memory, thêm rails-patterns; giữ bản sao lưu |
| Toolsai/auto-skill | f4e042cb17185722383164863f86fcb277e79f93 | Cài toolsai-auto-skill |
| MaTriXy/auto-skill | 71d13154782ff4023e885e5c75c27e0a77036090 | Cài matrixy-auto-skill, matrixy-auto-skill-guide, matrixy-skill-discovery; chưa bật CLI/MCP/hooks/telemetry |
| ECNU-ICALK/AutoSkill | 94c47ca488d4ba4117d20272e66d49b9877e68cf | Cài skills/autoskill; không nhập 5.592 SKILL.md còn lại thuộc dữ liệu mẫu/kho trải nghiệm |
| midudev/autoskills / autoskills.sh | CLI npm 0.3.6; registry 0ec725320d2137253ab2e68e7ba8a072148e741a | Đã chạy npx dry-run trên API, Web root và Studio; cài 9 bundle còn thiếu, xác minh 169 file theo SHA-256 registry |
| Kritt-ai/open-kritt | 980f58af2c7f3da4acb359482f5c9f79523f28ee | Cây nguồn không có SKILL.md; đây là ứng dụng nghiên cứu bảo mật dùng Docker/Node/model provider, chưa cài hoặc khởi chạy runtime |

Chín skill từ autoskills: bash-defensive-patterns, react-best-practices, composition-patterns, typescript-advanced-types, playwright-best-practices, vite, deploy-to-vercel, nodejs-backend-patterns, nodejs-best-practices. Các skill Go, frontend-design, accessibility và seo đã có nên không bị ghi đè bởi registry khác. Không có script deploy nào được chạy. Cài skill không phải là cấp quyền deploy hoặc gửi dữ liệu tới dịch vụ bên ngoài.

Các skill Toolsai và MaTriXy trùng tên upstream; chỉ sửa trường name trong frontmatter cho tên cục bộ duy nhất. Manifest ghi hash upstream, điều chỉnh cục bộ và hash từng file. Những mô tả khả năng hook/MCP trong skill MaTriXy không phải bằng chứng chúng đã hoạt động trong Codex. Skill discovery còn phụ thuộc công cụ đi kèm khi dùng chức năng đó.

## Bằng chứng cục bộ

- C:/Users/ASUS/.codex/skills/ecc-installation.json
- C:/Users/ASUS/.codex/skills/livento-extra-skill-installation.json
- C:/Users/ASUS/.codex/skills/autoskills-installation.json
- C:/Users/ASUS/.codex/skill-backups/20260912-ecc-update/

Đã đọc lại hash của 292 SKILL.md ECC, toàn bộ file năm skill mới và 169 file autoskills; không có mismatch. Hash chứng minh tính toàn vẹn với nguồn được chọn, không chứng minh mọi chỉ dẫn đúng hoặc đã được audit bảo mật. Một số entry autoskills mang trạng thái approved nhưng summary ghi review skipped (--no-review); không xem nhãn đó là bằng chứng đã audit. CLI/registry khai báo CC-BY-NC-4.0; từng skill có nguồn/giấy phép riêng, cần giữ provenance khi phân phối lại. Không thêm registry hoặc CLI vào dependencies sản phẩm.

## Cập nhật định kỳ

Automation Cập nhật tích hợp Livento vẫn chạy thứ Hai 09:00. Đã bổ sung sáu repository và autoskills.sh vào bước kiểm tra phiên bản/diff/khả năng tương thích. Automation hiện chỉ đọc các nguồn skill và báo thay đổi; không tự sửa thư viện Codex.

Yêu cầu bật cài/nâng cấp đa nguồn tự động toàn cục đã bị automatic approval review từ chối vì phạm vi thay đổi hành vi lâu dài quá rộng. Không bật updater khác để thay thế. Phương án thu hẹp để xem xét tiếp: chỉ những thư mục có trong ba manifest trên, không thêm nguồn hoặc skill mới; đối chiếu hash để giữ local edits, sao lưu trước, đọc toàn bộ diff, dừng khi có thay đổi script/hook/runtime hoặc cấu hình bảo mật, xác minh lại sau ghi. Chưa bật phương án này.

## Nguồn chính chủ

- https://github.com/affaan-m/ECC
- https://github.com/Toolsai/auto-skill
- https://github.com/MaTriXy/auto-skill
- https://github.com/ECNU-ICALK/AutoSkill
- https://github.com/midudev/autoskills
- https://www.autoskills.sh/
- https://github.com/Kritt-ai/open-kritt
