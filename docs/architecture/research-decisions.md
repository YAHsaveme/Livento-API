# Nghiên cứu và quyết định áp dụng

Đối chiếu ngày 06/09/2026. Nguồn dùng để chọn cách tổ chức phù hợp với mã nguồn thực tế, không để khẳng định một cây thư mục là tiêu chuẩn duy nhất của doanh nghiệp lớn.

| Nguồn chính thức / dự án gốc | Điều rút ra | Quyết định trong Livento |
|---|---|---|
| [Go: organizing a module](https://go.dev/doc/modules/layout) | `cmd` và `internal` giúp biểu đạt executable và giới hạn import | Giữ service modules, composition root và package internal; chia file trong cùng package để bảo toàn ranh giới |
| [Next.js project structure](https://nextjs.org/docs/app/getting-started/project-structure) | App Router hỗ trợ route groups và colocated implementation | Giữ groups trong apps/site; không ép Studio vào Next khi chức năng chưa được thay thế |
| [Bulletproof React project structure](https://github.com/alan2207/bulletproof-react/blob/master/docs/project-structure.md) | Tổ chức theo feature giúp quản lý dependency và code nghiệp vụ | Client theo chức năng, runtime-operations colocated; shared package chỉ cho hợp đồng dùng chung |
| [Microsoft Strangler Fig](https://learn.microsoft.com/en-us/azure/architecture/patterns/strangler-fig) | Chuyển đổi từng phần có lớp định tuyến và đường khôi phục | Giữ Vite đầy đủ và Next shell, manifest route/bridge cùng test ngăn đổi runtime sớm |
| [Sass @use](https://sass-lang.com/documentation/at-rules/use/) và [Sass import deprecation](https://sass-lang.com/documentation/breaking-changes/import/) | Module Sass hỗ trợ dependency rõ hơn `@import` | Đổi CSS nguồn thành SCSS, entrypoint dùng partial theo thứ tự cascade; không sửa CSS build output |
| [BEM naming](https://getbem.com/naming/) | Block/element/modifier thể hiện phạm vi component | SCSS module vận hành dùng namespace BEM; tên class không phản chiếu toàn bộ DOM nesting |
| [OpenAPI Specification](https://spec.openapis.org/oas/latest.html) | Hợp đồng mô tả operation, parameter, schema và response | Snapshot bốn AI OpenAPI, hash/provenance, embed catalog và facade spec; checker phát hiện drift |
| [OWASP Authorization Cheat Sheet](https://cheatsheetseries.owasp.org/cheatsheets/Authorization_Cheat_Sheet.html) | Quyền phải được xác thực ở server và đóng khi chưa cấu hình | JWT + user allowlist cho tài nguyên AI toàn cục, giữ tenant facade cho khách hàng |
| [OpenAI skills catalog](https://github.com/openai/skills) và [skill installer gốc](https://github.com/openai/skills/blob/main/skills/.system/skill-installer/SKILL.md) | Chọn skill đúng nhiệm vụ và kiểm tra nguồn trước khi cài | Kiểm tra catalog và skill sẵn có; dùng flow Livento, installer, Impeccable và browser. Không cài plugin ngoài phạm vi hoặc đổi toàn bộ toolchain chỉ để có phiên bản mới |

## Những lựa chọn có chủ ý

- Không nhân bản LLM/TTS/avatar inference sang Go. Livento điều phối và bảo vệ dữ liệu nghiệp vụ, AI giữ pipeline và model.
- Không mở entity/script toàn cục cho mọi owner workspace. Source AI hiện thiếu biên tenant tương ứng; công cụ operator có quyền riêng và cảnh báo phạm vi rõ ràng.
- Không xóa Next hoặc Vite chỉ vì trùng một số giao diện. Hai runtime có phạm vi khác nhau trong hợp đồng migration; khả năng quay lui có giá trị.
- Không nâng tất cả dependency lên major mới trong cùng lần chuyển cây thư mục. Sass được thêm với version khóa, npm audit được chạy; các nâng cấp khác cần kiểm thử riêng.
- Không coi CSS→SCSS là một cuộc thiết kế lại mọi breakpoint. Giữ cascade hiện hữu, đo responsive và viết module mới theo mobile trước.

## Skills và giới hạn công cụ

Đã đọc skill-installer, huy-ai-livestream-flow, Impeccable và browser workflow phù hợp. Lệnh Impeccable context không chạy được do thiếu engine binary; không báo detector đã pass. Review giao diện được thực hiện độc lập từ source và screenshot; kết quả và sửa đổi ghi trong báo cáo kiểm chứng. Catalog cài đặt không đòi thêm skill phù hợp nào tại thời điểm khảo sát; không tải hàng loạt plugin không liên quan. Mọi nguồn bên ngoài là tài liệu tham khảo, không thay quyền và yêu cầu của người dùng.
