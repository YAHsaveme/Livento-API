# Kiểm tra nguồn và cập nhật skill ngày 21/09/2026

Yêu cầu bổ sung đã được xử lý theo từng loại: **32 repository duy nhất** sau bỏ hai URL lặp. HEAD, full recursive tree và README công khai đã tải để sàng lọc; 51 tài liệu README/entrypoint chọn lọc đọc được. Không gọi việc sàng lọc là audit bảo mật toàn bộ code của 32 ứng dụng. Commit đầy đủ, trạng thái cây và đường dẫn SKILL.md nằm trong [tool-repositories.json](source-reviews/2026-09-21/tool-repositories.json).

## Kết quả cài và cập nhật

- **5 skill mới**: `security-and-hardening`, `observability-and-instrumentation`, `deprecation-and-migration`, `domain-modeling`, `ui-ux-pro-max`.
- **3 SKILL.md ECC cập nhật**: `cost-tracking`, `gateguard`, `security-review`. Chỉ ba entrypoint được thay; các file ECC khác giữ baseline cũ, không giả mạo đã nâng toàn bộ bundle.
- Dùng helper `skill-installer` ghim SHA vào staging, kiểm tra collision/local hash, rồi chép phạm vi được chọn. Có license nguồn, reference cần thiết và manifest hash. Không chạy installer upstream, npm/pip/uv, hook, MCP/runtime, hoặc sửa config Codex.
- Backup entrypoint ECC và manifest trước thay nằm ngoài skill discovery trong `.codex/skill-backups/2026-09-21-livento`. Manifest mới `.codex/skills/livento-reviewed-skill-installation.json`; [bản ghi portable](source-reviews/2026-09-21/installed-skills.json) chứa commit, file/hash và adaptation.
- Sau cài: **542 hash file khớp** = 481 baseline + 61 file mới. Hash là kiểm tra tính toàn vẹn, không chứng minh nội dung không có lỗi hoặc runtime an toàn. Các skill mới có thể dùng từ lượt tiếp theo.

Adaptation local: đưa hai shared checklist Addy vào từng bundle, đổi link `../../references/` thành local `references/shared/`; UI UX Pro Max dùng đường dẫn script thực của Codex, giữ search helpers/CSV, bỏ tests/fixtures và metadata agent. Không nhập kho trải nghiệm mẫu/hội thoại. Không chạy helper thiết kế tạo/ghi đè design system. Không kích hoạt workflow của skill chỉ vì vừa cài.

ECC diff: cost snapshot cache khác `costs.jsonl` là nguồn báo cáo; gateguard bổ sung giải thích partial apply; security-review sửa placeholder trong ví dụ tránh harness interpolation. Go/PostgreSQL vẫn dùng placeholder theo driver, không chuyển `$1` sang `?` theo ví dụ. Các thay đổi hook/runtime khác trong 188 path là ngoài phạm vi cập nhật này.

## Ma trận nguồn và quyết định

Filename match tính cả bản sao, fixture, tài liệu có tên skill.md và skill phát triển repo; không phải số skill nên cài. Việc không cài runtime không phải lỗi tải nguồn. Các quyết định dưới đây dành cho scope Facebook/notification hiện tại.

| Repository chính chủ tại commit đã đọc | Commit | Loại | Kết quả / tương thích / lý do |
|---|---|---|---|
| [Tencent/WeKnora](https://github.com/Tencent/WeKnora/tree/cc82e75cb5ca5ac0fc66386917810519054870f2) | `cc82e75cb5ca` | Ứng dụng RAG + skill CLI; 4 filename match | Chưa cài runtime/CLI. Hai skill cli phụ thuộc WeKnora server/auth; docs/api/skill.md là tài liệu API, không là gói skill. Chỉ nghiên cứu kiến trúc retrieval/tenant, chưa đưa tài liệu Livento vào hệ thống này. |
| [alibaba/open-code-review](https://github.com/alibaba/open-code-review/tree/533e4be253921dc2f2a3651d2dc30e857232cc48) | `533e4be25392` | CLI review + skill adapter; 4 filename match | Chưa cài/chạy: README nêu gửi diff và file tới model endpoint cấu hình. Livento chưa cho phép gửi code riêng tới dịch vụ mới; skill adapter không phải engine review độc lập. |
| [affaan-m/ECC](https://github.com/affaan-m/ECC/tree/2b6e839771e53096d8451a213d40dc64ec8acac0) | `2b6e839771e5` | Bộ skill + hooks/runtime khác; 903 filename match | Cập nhật 3 SKILL.md: cost-tracking, gateguard, security-review; giữ 292 skill hiện có. Không nâng toàn repo/hook/config. Baseline từng file được giữ trong manifest. |
| [ayghri/i-have-adhd](https://github.com/ayghri/i-have-adhd/tree/839872f9d1cd634fed642b4589ce7226199cc15f) | `839872f9d1cd` | Skill định dạng giao tiếp; 2 filename match | Không thêm vào bộ làm việc Livento lần này: ép style toàn lượt, nhắc trạng thái và next-step mỗi lần không phù hợp yêu cầu im lặng khi không có thay đổi; không gán tình trạng sức khỏe cho người dùng. |
| [stablyai/orca](https://github.com/stablyai/orca/tree/8297e1d388789e55fc2cd4973e0c82d1027f7c02) | `8297e1d38878` | Ứng dụng điều phối agent + adapter skills; 8 filename match | Không cài runtime/remote companion hay đổi môi trường Codex. Adapter skills cần Orca; không chứng minh thêm chất lượng cho lát cắt Facebook hiện tại. |
| [addyosmani/agent-skills](https://github.com/addyosmani/agent-skills/tree/dc27a9c2e13721158157632de61b4106c6c2a2a1) | `dc27a9c2e137` | Skill tĩnh; 25 filename match | Đã cài security-and-hardening, observability-and-instrumentation, deprecation-and-migration. Bổ sung shared references đúng commit và sửa link tương đối để độc lập với repo upstream. |
| [Tencent/BrowserSkill](https://github.com/Tencent/BrowserSkill/tree/5f48564bbcea92511bd011fe31859840fd6489b7) | `5f48564bbcea` | Skill + CLI/daemon/extension; 3 filename match | Không cài/bật browser runtime hoặc mượn profile đăng nhập; dùng browser tool đang được cấp trong task. Windows được README hỗ trợ nhưng không chứng minh daemon/extension đã được kiểm thử tại máy này. |
| [danieldev23/frida-ssl-bypass](https://github.com/danieldev23/frida-ssl-bypass/tree/37eb3e8cf63dd667a7e87c25288996dbd7c96f29) | `37eb3e8cf63d` | Tool Frida, không SKILL.md; 0 filename match | Không cài/chạy. Bypass TLS trên Android không cần cho tích hợp Graph API chính thức hoặc hardening Livento; không hạ xác thực TLS để làm connector hoạt động. |
| [yashab-cyber/HackGpt](https://github.com/yashab-cyber/HackGpt/tree/484344e3a5b40c06c7b58e7567500c23aecc87cc) | `484344e3a5b4` | Ứng dụng pentest/LLM; 0 filename match | Không cài/chạy scan hay model provider. Tuyên bố hiệu năng/bảo mật trong README chưa được Livento benchmark; không thay audit theo phạm vi được phép. |
| [nexu-io/open-design](https://github.com/nexu-io/open-design/tree/894d55466b4ab4bec328a037a405e09d01b793e7) | `894d55466b4a` | Desktop app + skill/template bundles; 537 filename match | Không nhập 537 file SKILL.md hàng loạt: có template/fixture/runtime-specific. Không cấu hình model/cloud service. Giữ brand và design system Livento hiện tại. |
| [nextlevelbuilder/ui-ux-pro-max-skill](https://github.com/nextlevelbuilder/ui-ux-pro-max-skill/tree/0d2b646cb6f48d8478f41417b2e8a5a30fd59175) | `0d2b646cb6f4` | Skill + tra cứu local Python/CSV; 13 filename match | Đã cài ui-ux-pro-max cùng references/data/helpers local, bỏ tests/fixtures và metadata agent. Đổi script path sang vị trí Codex; không cài CLI/plugin, không chạy persist/force hoặc tải font. |
| [calesthio/OpenMontage](https://github.com/calesthio/OpenMontage/tree/08e2151fa02de28a5d6a312b3d575692bf147ad7) | `08e2151fa02d` | Video production workflow + runtime/providers; 138 filename match | Chưa cài: nhiều skill trùng .agents/.claude, phụ thuộc media runtime/model. Không chạy render, mua credits hay dùng thay upstream AI đã khóa phạm vi. |
| [Nutlope/hallmark](https://github.com/Nutlope/hallmark/tree/13ac0ec7e148655948100b6396439e481361d690) | `13ac0ec7e148` | Skill thiết kế + theme/reference catalog; 1 filename match | Đã xem entrypoint; để tham khảo khi có yêu cầu thiết kế mới. Không tự áp theme/rotation/ghi log .hallmark vào UI vận hành Livento hiện tại; không phải runtime video. |
| [robert-mcdermott/ai-knowledge-graph](https://github.com/robert-mcdermott/ai-knowledge-graph/tree/4709a0530f1a02f210101cec79746c824e8e41da) | `4709a0530f1a` | Ứng dụng xây knowledge graph; 0 filename match | Không có SKILL.md trong tree đã kiểm tra. Chưa cài model/graph dependencies; không upload tài liệu riêng để tạo graph. |
| [google-labs-code/design.md](https://github.com/google-labs-code/design.md/tree/9bf8eae67128b6cc55ad9bf86665767deb4c11cd) | `9bf8eae67128` | Tool/repository design.md + skill phát triển nội bộ; 4 filename match | Bốn entrypoint nằm .agents/skills cho chính repo. Không coi là một skill Livento hoàn chỉnh; chưa thêm CLI/build chain hay đổi design tokens. |
| [0xranx/OpenContext](https://github.com/0xranx/OpenContext/tree/0649e7134346f6f5038a9b29cc5c824ae6a54f3f) | `0649e7134346` | Ứng dụng thu thập/ngữ cảnh; 0 filename match | Không có SKILL.md trong tree. Không bật thu thập màn hình/hội thoại hoặc thêm kho memory chứa dữ liệu riêng. |
| [Shad0w-ops/H.I.V.E](https://github.com/Shad0w-ops/H.I.V.E/tree/f8a4cb443e2cde0fa6ab2d87d822e7c85f45f856) | `f8a4cb443e2c` | Ứng dụng/framework; 0 filename match | Không có SKILL.md trong tree. Chưa cài runtime hoặc tự chạy thao tác bảo mật lên hệ thống; cần audit source theo use case trước tích hợp. |
| [Kritt-ai/open-kritt](https://github.com/Kritt-ai/open-kritt/tree/43e1d19a00ce50bd93253d1c6c3a48cfffbcc4c3) | `43e1d19a00ce` | Ứng dụng agent; 0 filename match | Chỉ đọc; 0 SKILL.md. Diff và Python/Docker/provider/Fast-mode nằm trong hồ sơ nguồn Facebook; không tự cài model/server. |
| [open-webui/open-webui](https://github.com/open-webui/open-webui/tree/0a7c15832fb30b1903753e83f81dc7d27e5b0944) | `0a7c15832fb3` | Ứng dụng Web UI cho LLM; 0 filename match | Không có SKILL.md trong tree. Không dựng dịch vụ mới, cấu hình model hoặc nhập hội thoại Livento. |
| [THU-MAIC/OpenMAIC](https://github.com/THU-MAIC/OpenMAIC/tree/ec20ba345f47911981eaf59b9e83aa91097a8a37) | `ec20ba345f47` | Ứng dụng + skill runtime/curriculum; 26 filename match | Skill phụ thuộc môi trường OpenMAIC; chưa có nhu cầu trong Facebook commerce. Không khởi tạo lớp học, agent runtime hoặc import corpus. |
| [miuuyy/codex-chatgpt-web](https://github.com/miuuyy/codex-chatgpt-web/tree/eaf4f09ae92d4dc4429fa597b0861663138f08f8) | `eaf4f09ae92d` | Launcher/model/browser bridge; 0 filename match | Không có SKILL.md. Không chạy installer hay thay model provider, đăng nhập profile, MCP hoặc Codex toàn cục. |
| [AhmadIbrahiim/Website-downloader](https://github.com/AhmadIbrahiim/Website-downloader/tree/130ad63d7163c19df64322556ca9c260eef353be) | `130ad63d7163` | Ứng dụng wget/archive; 0 filename match | Không có SKILL.md. Không cần mirror website cho kế hoạch API; không tải site có phiên đăng nhập hoặc nguồn riêng. |
| [drawdb-io/drawdb](https://github.com/drawdb-io/drawdb/tree/1e6349ec98698ed841fdcbb15f594f5578212f5a) | `1e6349ec9869` | Ứng dụng ERD; 0 filename match | Không có SKILL.md. Dùng Mermaid/tài liệu local cho schema dự kiến; không upload schema hoặc dựng/share server mới. |
| [viettranx/3dviz-pro-max](https://github.com/viettranx/3dviz-pro-max/tree/d077e0e68915c25be8e71d74684d3144fd1c2aca) | `d077e0e68915` | Skill 3D + templates/capture helpers; 1 filename match | Chưa cài: GPU/Three.js/capture workflow chưa cần cho Facebook/notification. Không đưa hình mô phỏng thành số liệu hoặc chức năng AI KOL thật. |
| [huytranvan2010/AI-auto-generate-video](https://github.com/huytranvan2010/AI-auto-generate-video/tree/66507ab98c8ed81bcfdbc1cc31cc634d068bc127) | `66507ab98c8e` | Pipeline video + skill tạo template; 2 filename match | Skill gắn với runtime/templates của app. Không cài npm/TTS hoặc sửa upstream AI; nghiên cứu contract media riêng nếu có nhu cầu sau. |
| [ChromeDevTools/chrome-devtools-mcp](https://github.com/ChromeDevTools/chrome-devtools-mcp/tree/61780c7498a447771127d1fd3b2454fc4ae4ba28) | `61780c7498a4` | MCP/CLI runtime + skills; 7 filename match | Không thêm MCP server/config, browser runtime hay telemetry. Kỹ thuật debug có thể tham khảo; tool browser hiện hữu vẫn là đường dùng trong task này. |
| [tt-a1i/archify](https://github.com/tt-a1i/archify/tree/5289f6867f048a7450ec5718f58459613a84cf41) | `5289f6867f04` | Skill vẽ kiến trúc + asset/helpers; 2 filename match | Để tham khảo khi cần artifact tương tác; Mermaid đã mô tả đủ kế hoạch lần này. Chưa nhập template/helper hoặc chạy npx global. |
| [h4ckf0r0day/obscura](https://github.com/h4ckf0r0day/obscura/tree/1a3169da276d7720732c7b20535474942917fb83) | `1a3169da276d` | Browser engine Rust + skill adapter; 1 filename match | Không cài/chạy engine, proxy hay browser thay thế. Adapter SKILL.md không biến engine thành skill tĩnh độc lập; không cần anti-detect cho đọc tài liệu Meta. |
| [mattpocock/skills](https://github.com/mattpocock/skills/tree/c55ee46073ed923f86ce59a5eb3b6d895095d1b7) | `c55ee46073ed` | Bộ skill tĩnh, một số workflow publish/setup; 38 filename match | Đã cài domain-modeling và hai format đi kèm. Không cài to-spec/setup/issue publishing/hook workflows; chuẩn dự án và chỉ dẫn người dùng ưu tiên hơn cách đặt file mặc định của skill. |
| [VersusControl/devops-ai-guidelines](https://github.com/VersusControl/devops-ai-guidelines/tree/ddbffea6ed96f4cee577405c40854846d6c24f17) | `ddbffea6ed96` | Tài liệu học/quy trình; 0 filename match | Không có SKILL.md. Giữ làm nguồn tham khảo, không đặt tên lại tài liệu thành skill chính chủ hay chạy hạ tầng ví dụ. |
| [github/spec-kit](https://github.com/github/spec-kit/tree/d4229c071c7ea3885b43e8a7739847300f618f13) | `d4229c071c7e` | CLI/templates/process + repo-maintenance skills; 2 filename match | Hai SKILL.md thuộc .github/skills phát triển repo, không đồng nghĩa cài được toàn Spec Kit. Không chạy specify init hoặc ghi cấu hình/template đè hai dự án. |
| [cporter202/agentic-ai-apis](https://github.com/cporter202/agentic-ai-apis/tree/e9b867873a8017ee0e64ebe518ee9ef1fa3706f1) | `e9b867873a80` | Danh mục API; 0 filename match | Không có SKILL.md. Chỉ khám phá; endpoint/quota/chi phí phải kiểm tra lại ở nhà cung cấp chính chủ, không tự tích hợp mọi dịch vụ được liệt kê. |

## Nguồn ban đầu, MiroFish và chính sách cập nhật

### Đối chiếu lại trong cùng ngày

Snapshot đầu lúc 09:22 UTC nằm trong `tool-repositories.json`; kiểm tra 09:46 UTC ghi thêm hai HEAD thay đổi của open-code-review và Orca trong [post-update-audit.json](source-reviews/2026-09-21/post-update-audit.json). Đã đọc diff `action.yml`: open-code-review thêm `llm_protocol` (anthropic/openai/openai-responses), ưu tiên cấu hình explicit và đưa vào checkpoint fingerprint; không áp GitHub Action này vào Livento.

Lần kiểm tra cuối lúc **14:53 UTC / 21:53 Asia/Saigon** so với HEAD đã xác minh 09:46: **37 repository có kết quả xác minh, 27 không đổi, 10 đổi; không có SKILL.md nào đổi trong 10 diff mới**. [final-source-audit.json](source-reviews/2026-09-21/final-source-audit.json) chứa đầy đủ commit, compare URL và mọi path. Không dùng bảng snapshot ban đầu để tuyên bố các ứng dụng đó vẫn ở HEAD cũ.

| Nguồn | HEAD tại kiểm tra cuối | Diff so kỳ 09:46 / quyết định |
|---|---|---|
| WeKnora | `4640a1ea0cf73fe84c56da7b48ea6a44514a0fd7` | 9 path reranker/vendor/model parity; runtime chưa dùng, không nâng |
| open-code-review | `01cf7ff8b94c5087205eaf47a6e67f94dabb2a32` | 37 path provider/config/rules/review; không gửi mã riêng tới model mới |
| Orca | `4aaa6c7fb48513e1e1e037eb648f0ab81826aeb3` | 150 path mobile/web bridge, clipboard/preview/control và tests; chưa audit toàn runtime, không cài |
| BrowserSkill | `c1e505273526946b86008e1299ebedec375bb35b` | 6 path dsh plugin runner/docs/tests; không thêm daemon/extension |
| OpenDesign | `f2e649efb2bebf86e2d047b1d5ff7a404fbda5d1` | 18 path daemon/web runtime và tests; không thay UI/agent runtime Livento |
| UI UX Pro Max | `dcc40ff5133ef78276117db0cc34e7b83cc8aeba` | Chỉ README thêm hướng dẫn output-token limit Claude Code. Skill/data/helper vừa cài không đổi; không sửa biến/config toàn cục hoặc cài lại byte giống nhau |
| OpenMAIC | `df16d7e322495ea6f18ee5c54851925ef90effcc` | 32 path export/media/editor/renderer; đã đọc manifest: editor 0.0.7→0.0.8, renderer 0.1.9→0.1.10. Không tích hợp runtime |
| drawDB | `9f405eac0c38f9d3a73d42c67d9ec947657fd01d` | 69 path UI editor/relationship/import; không upload schema |
| Chrome DevTools MCP | `5068584894c8f508e98bb6ea87ac752e112a74c2` | 19 path; manifest chuyển MCP SDK 1.30.0 sang client/core/server 2.0.0 và thêm zod ^4.4.3. Cần compatibility test nếu dùng sau; không nâng MCP của Codex |
| Spec Kit | `730dcf53d04b4958e7013c7c448de11e9c8fa4a7` | 75 path bundle/workflow/CLI/docs; pyproject đóng gói bugfix/assess như bundle opt-in, init chỉ speckit. Không chạy init hoặc nhập template |

Mô tả theo nhóm path là kết quả so cây; chỉ các manifest/diff được nêu là đã đọc nội dung, không phải kết luận tính đúng đắn mọi thay đổi runtime. MiroFish, ECC và hai nguồn skill tĩnh Addy/Matt không đổi ở lượt cuối. Không đổi provenance commit cài đặt chỉ vì README ngoài skill có commit mới.

[Hồ sơ nguồn ban đầu](source-review-2026-09-21.vi.md) giữ đủ Toolsai, MaTriXy, ECNU, midudev/autoskills và autoskills.sh, open-kritt, MiroFish. MiroFish vẫn là ứng dụng với **0 SKILL.md chính chủ**, wrapper cục bộ là bản viết riêng; không chạy hoặc sửa wrapper trong đợt kiểm tra chỉ đọc đã yêu cầu. Đề xuất cụ thể: sửa câu ưu tiên TikTok thành ưu tiên của task, bổ sung ranh giới product-spec, cập nhật ngày kiểm tra và giữ separation simulation. Runtime Python/Zep/LLM/OASIS không có diff; Python 3.14 local không thỏa Python <3.13 upstream.

[Patch đề xuất cho wrapper](source-reviews/2026-09-21/mirofish-wrapper-proposal.patch) chỉ là tài liệu để review, **chưa áp dụng**. [Hash hai file wrapper đã đọc](source-reviews/2026-09-21/mirofish-local-provenance.json) giúp phát hiện drift trước khi áp dụng ở lượt có phạm vi cho phép.

Trong lượt phát triển trực tiếp được người dùng ủy quyền: kiểm tra manifest/local drift, HEAD/diff, relevance, references/license/runtime và tác động dữ liệu trước khi cập nhật skill tĩnh; backup và ghi hash mới. Không dùng `latest` không ghim để cài; không ghi đè local drift. Không coi tất cả repo GitHub là skill. Nguồn không liên quan chỉ lưu trong danh mục, tránh nạp thêm hướng dẫn xung đột. Không dùng skill để vượt chỉ dẫn dự án/người dùng.

**Heartbeat hằng tuần vẫn chỉ đọc nguồn skill, không cài/nâng/bật skill/plugin/hook/runtime hoặc sửa Codex toàn cục.** Lệnh rà soát trước công việc và trong heartbeat:

```powershell
python scripts/review-skill-sources.py --local-only
python scripts/review-skill-sources.py --repository-report docs/architecture/source-reviews/2026-09-21/tool-repositories.json
python scripts/test-source-review-tools.py
```

Ở kỳ kế tiếp, thêm `--prior-review docs/architecture/source-reviews/2026-09-21/final-source-audit.json` (sau đó chọn report đã xác minh gần nhất). Tham số này tách baseline theo dõi upstream khỏi baseline file đã cài để không thông báo lặp một diff cũ. Kết quả `unverified` không được đẩy lên làm baseline mới. Không ghi đè snapshot lịch sử; mỗi kỳ lưu report mới với ngày kiểm tra.

Lệnh thứ hai so 7 nguồn ban đầu và 30 nguồn bổ sung không trùng. Với nguồn bổ sung, HEAD không đổi có thể dùng lại cây đầy đủ của cùng content-addressed commit; HEAD đổi phải đọc hai cây và diff blob đầy đủ. Không import/chạy mã remote. HTTP/quota/tree không đủ bằng chứng là `unverified`, không là `unchanged`; lưu lỗi để thử lại kỳ sau, chỉ báo khi ảnh hưởng quyết định Livento. Không upload file, conversation, schema hay credentials. Không dùng report cũ để tuyên bố HEAD luôn mới nhất trong tương lai.

Việc hoàn tất đợt kiểm tra/cài skill này không phải bảo đảm backend/frontend/database/AI đã vận hành production. Công việc triển khai theo [backlog Facebook](facebook-platform-integration-plan.vi.md) và [notification](notification-platform-plan.vi.md), với acceptance và gate riêng.
