# Skill và toolchain local — 22/09/2026

Theo yêu cầu mới, đã mở rộng từ rà soát tĩnh sang cài và chạy CLI/helper local. **376 skill mới** từ các nguồn đã chỉ định được cài vào thư viện Codex; 5 skill đã cài trước được giữ nguyên. Bộ **292 skill ECC** được kiểm tra toàn bộ 584 file, cập nhật một script `observe.sh` theo upstream; không đăng ký hoặc chạy hook thu thập hội thoại.

20 repository có bộ skill được ghim commit: WeKnora, OpenCodeReview, ECC, i-have-adhd, Orca, Addy Osmani, BrowserSkill, Open Design, UI UX Pro Max, OpenMontage, Hallmark, DESIGN.md, OpenMAIC, 3dviz, AI-auto-generate-video, Chrome DevTools, Archify, Obscura, Matt Pocock và Spec Kit. Không nhập bản dịch trùng, fixture hoặc kho trải nghiệm mẫu AutoSkill. OpenMontage dùng bộ `.agents/skills` canonical; biến thể `video_toolkit` của Claude trùng tên chuẩn hóa với `video-toolkit` đã cài.

## Đã chạy được

| Công cụ | Phiên bản / nguồn | Bằng chứng local | Giới hạn nghiệm thu |
|---|---|---|---|
| OpenCodeReview | npm 1.12.8; binary `5c7b383` | `--version` pass; binary Windows từ optional package | Chưa gửi code cho LLM hoặc chạy review Livento |
| Chrome DevTools MCP/CLI | npm 1.9.0 | `--version` pass | Chưa đăng ký MCP trong Codex; telemetry/update check tắt trong launcher; không thay browser tool hiện hữu |
| DESIGN.md | npm 0.4.0 | `--help` pass | Chưa thay design system Livento |
| UI Pro CLI | npm 2.2.3 | `--version` pass | Bộ skill dùng commit riêng đã ghim, không chạy init lên repo |
| autoskills | npm 0.3.6 | `--help` pass | Không bật tự ghi skill theo cwd; metadata license CC-BY-NC-4.0 cần được đối chiếu trước phân phối thương mại |
| BrowserSkill | release CLI 0.3.0 | SHA-256 khớp release asset; `--version` pass | Extension/quyền browser chưa cấp; không khởi động daemon |
| Obscura | release 0.2.3, Windows thông thường | SHA-256 khớp release asset; `--version` pass | Không dùng bản stealth, không crawl Facebook hoặc website khách hàng |
| WeKnora CLI | source `58260d192c406374b565ebbd21fd4dfb49ade543` | Build Go pass; `--help` pass | RAG server/model chưa cấu hình; chưa upload tài liệu |
| Spec Kit | PyPI `specify-cli==1.0.8`, Python 3.12.13 riêng | Help/version và `init` Codex skills trong thư mục thử nghiệm pass | Không scaffold lại API/Web; scaffold thử nghiệm không là project đã hoàn thiện |
| Archify | source `5289f6867f048a7450ec5718f58459613a84cf41` | CLI help pass | Chưa nghiệm thu render/export/browser |
| UI UX Pro Max search | bundle đã kiểm tra | Truy vấn local về accessible error states trả kết quả | Không áp theme hoặc ghi token thiết kế mới vào Livento |

Nguồn package chính chủ: [OpenCodeReview](https://github.com/alibaba/open-code-review), [Chrome DevTools](https://github.com/ChromeDevTools/chrome-devtools-mcp), [DESIGN.md](https://github.com/google-labs-code/design.md), [UI Pro](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill), [BrowserSkill](https://github.com/Tencent/BrowserSkill), [Obscura](https://github.com/h4ckf0r0day/obscura), [WeKnora](https://github.com/Tencent/WeKnora), [Spec Kit](https://github.com/github/spec-kit). Ngày kiểm tra: 21/09 UTC–22/09 Asia/Saigon; đây là snapshot, không khẳng định moving HEAD không thay đổi sau thời điểm kiểm tra.

## Vị trí và cách dùng

- Skill: `%USERPROFILE%\.codex\skills`.
- Toolchain riêng: `%USERPROFILE%\.local\share\livento-toolchain`; có `npm/package-lock.json`, môi trường Python riêng, release assets kiểm tra SHA-256, nguồn ghim commit và thư mục smoke test.
- Manifest mới: `livento-expanded-skill-installation.json`; manifest ECC nâng từ hash entrypoint lên hash tất cả file. Backup: `%USERPROFILE%\.codex\skill-backups\2026-09-22-expanded`.
- Launcher: `scripts/Invoke-LocalTool.ps1 -Tool ocr -ToolArguments '--version'`. Mặc định `--help`; không tự cài/update/start service. Dùng `-Tool archify`, `uiux-search`, `weknora`, `specify`, `designmd`, `uipro`, `autoskills`, `bsk`, `obscura`, `chrome-devtools` hoặc `chrome-devtools-mcp` khi phù hợp.
- Launcher chỉ đặt biến môi trường trong process và khôi phục sau khi chạy. Không sửa PATH toàn cục, Codex config, plugin registry hoặc hook registration.

Skill chuyên biệt/runtime được namespaced và `allow_implicit_invocation: false`; có thể gọi rõ bằng tên trong manifest. Các skill kỹ thuật Addy phù hợp được phép chọn tự động, trừ hướng dẫn meta và launch. Đây là cơ chế tránh áp dụng nhầm một bộ theme, crawler hoặc workflow publish lên yêu cầu không liên quan. Mỗi lần dùng vẫn tuân thủ phạm vi và yêu cầu người dùng. Skill mới khả dụng trong lượt tiếp theo.

## Kiểm chứng và phần không tự kích hoạt

Evidence có thể kiểm tra trong [source-reviews/2026-09-22](source-reviews/2026-09-22/): manifest với đường dẫn portable, hash toàn bộ file, npm lock/audit, digest release và hash wrapper MiroFish. File export chỉ dùng làm bằng chứng; manifest cài đặt thực vẫn ở thư viện skill local. `local-integrity.json` được kiểm tra lại 22/09 16:38 UTC; tất cả 4.820 mục khớp.

Kiểm tra manifest sau cài: **4.820 mục hash match** (có 61 mục lặp giữa manifest cũ và mới, không phải 4.820 file duy nhất). **381 entrypoint** trong manifest mở rộng parse YAML thành công; đã sửa cách quote description của hai skill OpenMontage. `npm audit` của prefix CLI báo **0 advisory đã biết** tại thời điểm kiểm tra; điều này không chứng minh không có lỗi bảo mật. 12 test của công cụ source-review/capacity pass.

MiroFish vẫn là ứng dụng upstream không có `SKILL.md` chính chủ. Wrapper local đã cập nhật ưu tiên Facebook, hai repo cấm sửa, Python compatibility và tách simulation/observed data. Chưa cài dependency MiroFish hoặc chạy LLM/Zep Cloud. Các repo còn lại không có skill chính chủ (Open WebUI, OpenContext, HackGpt, Frida SSL bypass, H.I.V.E, drawDB, website downloader, open-kritt, v.v.) vẫn được ghi trong danh mục nguồn; không đổi tên ứng dụng thành skill hay khởi động dịch vụ chỉ để tăng số lượng cài.

Rà soát hàng tuần giữ chế độ chỉ đọc đối với cài đặt/global settings. Lượt tương tác được người dùng ủy quyền có thể cập nhật sau khi đối chiếu commit/hash/khả năng tương thích. Không dùng “latest” động để âm thầm thay binary đã nghiệm thu. Trạng thái nguồn và dependency không thay thế [nghiệm thu Facebook](facebook-delivery-roadmap.vi.md).
