-- LIVENTO commercial catalog and plan entitlements.
-- Prices and benefits are approved in the 2026 commercial pricing document.
-- Payment orders continue to charge amount_vnd; original_amount_vnd is display-only.

ALTER TABLE tenant_members
    DROP CONSTRAINT IF EXISTS tenant_members_role_check;
ALTER TABLE tenant_members
    ADD CONSTRAINT tenant_members_role_check
        CHECK (role IN ('owner', 'admin', 'content', 'operator', 'moderator', 'viewer', 'member'));

ALTER TABLE tenant_invitations
    DROP CONSTRAINT IF EXISTS tenant_invitations_role_check;
ALTER TABLE tenant_invitations
    ADD CONSTRAINT tenant_invitations_role_check
        CHECK (role IN ('admin', 'content', 'operator', 'moderator', 'viewer', 'member'));

ALTER TABLE service_plans
    DROP CONSTRAINT IF EXISTS service_plans_billing_period_months_check;

ALTER TABLE service_plans
    ADD COLUMN original_amount_vnd BIGINT,
    ADD COLUMN monthly_equivalent_vnd BIGINT,
    ADD COLUMN billing_period_unit VARCHAR(16) NOT NULL DEFAULT 'month',
    ADD COLUMN billing_period_count SMALLINT NOT NULL DEFAULT 1,
    ADD COLUMN badge VARCHAR(80) NOT NULL DEFAULT '',
    ADD COLUMN value_note VARCHAR(240) NOT NULL DEFAULT '',
    ADD COLUMN cta_label VARCHAR(80) NOT NULL DEFAULT 'Chọn gói',
    ADD COLUMN benefit_groups JSONB NOT NULL DEFAULT '[]'::jsonb,
    ADD COLUMN entitlements JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN catalog_version INTEGER NOT NULL DEFAULT 1;

UPDATE service_plans
SET original_amount_vnd = amount_vnd
WHERE original_amount_vnd IS NULL;

ALTER TABLE service_plans
    ALTER COLUMN original_amount_vnd SET NOT NULL,
    ALTER COLUMN original_amount_vnd SET DEFAULT 0,
    ADD CONSTRAINT service_plans_billing_period_months_check
        CHECK (billing_period_months BETWEEN 0 AND 36),
    ADD CONSTRAINT service_plans_original_price_check
        CHECK (original_amount_vnd >= amount_vnd),
    ADD CONSTRAINT service_plans_monthly_equivalent_check
        CHECK (monthly_equivalent_vnd IS NULL OR monthly_equivalent_vnd >= 0),
    ADD CONSTRAINT service_plans_billing_period_check
        CHECK (
            billing_period_unit IN ('trial', 'day', 'month')
            AND billing_period_count BETWEEN 1 AND 36
        ),
    ADD CONSTRAINT service_plans_benefit_groups_array_check
        CHECK (jsonb_typeof(benefit_groups) = 'array'),
    ADD CONSTRAINT service_plans_entitlements_object_check
        CHECK (jsonb_typeof(entitlements) = 'object'),
    ADD CONSTRAINT service_plans_catalog_version_check
        CHECK (catalog_version > 0);

CREATE TABLE plan_entitlement_definitions (
    key VARCHAR(80) PRIMARY KEY,
    group_key VARCHAR(50) NOT NULL,
    label VARCHAR(160) NOT NULL,
    description VARCHAR(500) NOT NULL DEFAULT '',
    value_type VARCHAR(20) NOT NULL,
    unit VARCHAR(40) NOT NULL DEFAULT '',
    enforcement_mode VARCHAR(30) NOT NULL DEFAULT 'catalog',
    sort_order INTEGER NOT NULL DEFAULT 100,
    is_public BOOLEAN NOT NULL DEFAULT TRUE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    CONSTRAINT plan_entitlement_value_type_check
        CHECK (value_type IN ('boolean', 'integer', 'string')),
    CONSTRAINT plan_entitlement_enforcement_check
        CHECK (enforcement_mode IN ('catalog', 'quota', 'configuration', 'provider'))
);

CREATE TRIGGER trg_plan_entitlement_definitions_updated_at
BEFORE UPDATE ON plan_entitlement_definitions
FOR EACH ROW EXECUTE FUNCTION set_updated_at();

INSERT INTO plan_entitlement_definitions
    (key, group_key, label, description, value_type, unit, enforcement_mode, sort_order)
VALUES
    ('ai_hosts', 'ai', 'AI KOL', 'Số AI KOL có thể cấu hình trong workspace.', 'integer', 'AI KOL', 'quota', 10),
    ('custom_voice_slots', 'ai', 'Giọng tùy chỉnh/BYOK', 'Số khe giọng tùy chỉnh có xác nhận quyền sử dụng.', 'integer', 'khe', 'quota', 20),
    ('persona_versions', 'ai', 'Phiên bản persona', 'Lưu và quản lý phiên bản persona, giọng điệu và cách xưng hô.', 'boolean', '', 'configuration', 30),
    ('products', 'content', 'Sản phẩm', 'Số sản phẩm tối đa trong workspace.', 'integer', 'sản phẩm', 'quota', 40),
    ('scripts', 'content', 'Kịch bản', 'Số kịch bản bán hàng tối đa.', 'integer', 'kịch bản', 'quota', 50),
    ('script_generations', 'content', 'Lượt tạo kịch bản AI', 'Lượt tạo nội dung bằng AI trong chu kỳ gói.', 'integer', 'lượt', 'quota', 60),
    ('csv_import', 'content', 'Nhập CSV', 'Nhập hàng loạt sản phẩm và kịch bản.', 'boolean', '', 'configuration', 70),
    ('ab_scripts', 'content', 'A/B kịch bản', 'Tạo và so sánh nhiều biến thể kịch bản.', 'boolean', '', 'configuration', 80),
    ('approval_workflow', 'team', 'Luồng phê duyệt', 'Kiểm duyệt nội dung và thao tác theo nhiều cấp.', 'boolean', '', 'configuration', 90),
    ('members', 'team', 'Thành viên', 'Số thành viên tối đa trong workspace.', 'integer', 'thành viên', 'quota', 100),
    ('advanced_roles', 'team', 'Vai trò nâng cao', 'Vai trò Content, Operator, Moderator và Viewer.', 'boolean', '', 'configuration', 110),
    ('stream_sessions', 'stream', 'Phiên livestream', 'Số phiên livestream trong chu kỳ gói.', 'integer', 'phiên', 'quota', 120),
    ('room_minutes', 'stream', 'Thời lượng phòng', 'Tổng thời lượng phòng livestream trong chu kỳ.', 'integer', 'phút', 'quota', 130),
    ('max_session_minutes', 'stream', 'Tối đa mỗi phiên', 'Giới hạn thời lượng của một phiên livestream.', 'integer', 'phút', 'quota', 140),
    ('ai_kol_minutes', 'stream', 'Phút AI KOL', 'Thời lượng phát hình/giọng AI KOL trong chu kỳ.', 'integer', 'phút', 'quota', 150),
    ('voice_replies', 'stream', 'Phản hồi bằng giọng nói', 'Số phản hồi AI bằng giọng nói trong chu kỳ.', 'integer', 'phản hồi', 'quota', 160),
    ('platform_connections', 'platform', 'Kết nối nền tảng', 'Số cấu hình kết nối mạng xã hội được lưu.', 'integer', 'kết nối', 'quota', 170),
    ('concurrent_platforms', 'platform', 'Nền tảng đồng thời', 'Số nền tảng có thể phát cùng lúc.', 'integer', 'nền tảng', 'provider', 180),
    ('manual_rtmp', 'platform', 'RTMP thủ công', 'Phát qua máy chủ RTMP chính thức khi tài khoản đủ điều kiện.', 'boolean', '', 'provider', 190),
    ('realtime_comments', 'engagement', 'Bình luận thời gian thực', 'Đọc, phân loại và phản hồi bình luận trực tiếp.', 'boolean', '', 'provider', 200),
    ('purchase_intent', 'engagement', 'Ý định mua hàng', 'Nhận diện và ưu tiên bình luận có ý định mua.', 'boolean', '', 'configuration', 210),
    ('sentiment_analysis', 'engagement', 'Cảm xúc thời gian thực', 'Phân tích cảm xúc của người xem.', 'boolean', '', 'configuration', 220),
    ('operator_interrupt', 'engagement', 'Operator can thiệp AI', 'Sửa, duyệt, bỏ qua hoặc ngắt phản hồi AI.', 'boolean', '', 'configuration', 230),
    ('moderation_level', 'safety', 'Mức kiểm duyệt', 'Cấp độ kiểm duyệt nội dung và rủi ro.', 'string', '', 'configuration', 240),
    ('custom_banned_keywords', 'safety', 'Từ khóa cấm tùy chỉnh', 'Số từ khóa cấm do workspace cấu hình.', 'integer', 'từ khóa', 'quota', 250),
    ('industry_rules', 'safety', 'Luật theo ngành', 'Luật kiểm duyệt tùy chỉnh theo ngành/sản phẩm/KOL.', 'boolean', '', 'configuration', 260),
    ('critical_alerts', 'safety', 'Cảnh báo Critical', 'Cảnh báo nghiêm trọng và luồng xử lý nhiều cấp.', 'boolean', '', 'configuration', 270),
    ('max_resolution', 'quality', 'Độ phân giải', 'Độ phân giải phát hình tối đa mặc định của gói.', 'string', '', 'configuration', 280),
    ('max_fps', 'quality', 'Tốc độ khung hình', 'Tốc độ khung hình tối đa mặc định.', 'integer', 'fps', 'configuration', 290),
    ('watermark', 'quality', 'Watermark', 'Chế độ watermark trên đầu ra.', 'string', '', 'configuration', 300),
    ('branding_level', 'quality', 'Thương hiệu hóa', 'Mức tùy chỉnh logo, màu, CTA, intro/outro và overlay.', 'string', '', 'configuration', 310),
    ('recording_minutes', 'storage', 'Thời lượng ghi hình', 'Tổng thời lượng ghi hình trong chu kỳ.', 'integer', 'phút', 'quota', 320),
    ('storage_gb', 'storage', 'Dung lượng lưu trữ', 'Dung lượng lưu trữ tối đa.', 'integer', 'GB', 'quota', 330),
    ('data_retention_days', 'storage', 'Lưu dữ liệu', 'Thời gian giữ dữ liệu vận hành và phân tích.', 'integer', 'ngày', 'configuration', 340),
    ('analytics_level', 'analytics', 'Mức phân tích', 'Phạm vi báo cáo và phân tích của gói.', 'string', '', 'configuration', 350),
    ('csv_export', 'analytics', 'Xuất CSV', 'Xuất dữ liệu và báo cáo dạng CSV.', 'boolean', '', 'configuration', 360),
    ('analytics_api', 'analytics', 'Analytics API', 'Truy cập dữ liệu phân tích qua API.', 'boolean', '', 'configuration', 370),
    ('signed_webhook', 'analytics', 'Webhook có chữ ký', 'Webhook outbound được ký để xác minh nguồn.', 'boolean', '', 'configuration', 380),
    ('scheduled_reports', 'analytics', 'Báo cáo tự động', 'Báo cáo định kỳ qua email.', 'boolean', '', 'configuration', 390),
    ('budget_guard_level', 'governance', 'Budget Guard', 'Mức bảo vệ ngân sách và tự động giảm chất lượng/khóa.', 'string', '', 'configuration', 400),
    ('support_response_hours', 'support', 'Thời gian phản hồi', 'Thời gian phản hồi hỗ trợ ban đầu tối đa trong giờ làm việc.', 'integer', 'giờ', 'catalog', 410),
    ('onboarding_level', 'support', 'Onboarding', 'Mức hỗ trợ thiết lập và đánh giá hiệu quả.', 'string', '', 'catalog', 420),
    ('early_access', 'support', 'Truy cập sớm', 'Quyền thử nghiệm tính năng mới trước.', 'boolean', '', 'catalog', 430)
ON CONFLICT (key) DO UPDATE SET
    group_key = EXCLUDED.group_key,
    label = EXCLUDED.label,
    description = EXCLUDED.description,
    value_type = EXCLUDED.value_type,
    unit = EXCLUDED.unit,
    enforcement_mode = EXCLUDED.enforcement_mode,
    sort_order = EXCLUDED.sort_order,
    is_public = EXCLUDED.is_public;

INSERT INTO service_plans (
    code, name, description, amount_vnd, original_amount_vnd, monthly_equivalent_vnd,
    billing_period_months, billing_period_unit, billing_period_count, features,
    benefit_groups, entitlements, badge, value_note, cta_label, catalog_version,
    is_active, is_featured, checkout_enabled, sort_order
)
VALUES
(
    'free', 'Free', 'Thử KOL AI trong môi trường mô phỏng trước khi phát thật.',
    0, 0, 0, 0, 'trial', 1,
    '[
      "01 AI KOL mẫu tiếng Việt với phong cách bán hàng cơ bản",
      "Tối đa 05 sản phẩm, 03 kịch bản và 03 lượt tạo kịch bản AI",
      "05 phút AI KOL và tối đa 20 phản hồi bằng giọng nói",
      "Simulator bình luận và tương tác thời gian thực",
      "Xem trước 720p có watermark",
      "Kiểm duyệt tự động nội dung nguy hiểm, spam, gian lận và claim rủi ro",
      "Theo dõi phút sử dụng, phản hồi và credit",
      "01 người dùng; dữ liệu lưu 03 ngày"
    ]'::jsonb,
    '[
      {"title":"AI & nội dung","items":["01 AI KOL mẫu tiếng Việt, phong cách bán hàng cơ bản","05 sản phẩm, 03 kịch bản, 03 lượt tạo kịch bản AI","05 phút AI KOL, tối đa 20 phản hồi giọng nói"]},
      {"title":"Trải nghiệm an toàn","items":["Simulator bình luận và tương tác realtime","Preview 720p có watermark","Kiểm duyệt tự động nội dung nguy hiểm, spam, gian lận và claim rủi ro"]},
      {"title":"Quản trị","items":["Hiển thị usage phút, phản hồi và credit","01 người dùng","Dữ liệu lưu 03 ngày"]}
    ]'::jsonb,
    '{"ai_hosts":1,"custom_voice_slots":0,"persona_versions":false,"products":5,"scripts":3,"script_generations":3,"csv_import":false,"ab_scripts":false,"approval_workflow":false,"members":1,"advanced_roles":false,"stream_sessions":0,"room_minutes":0,"max_session_minutes":0,"ai_kol_minutes":5,"voice_replies":20,"platform_connections":0,"concurrent_platforms":0,"manual_rtmp":false,"realtime_comments":false,"purchase_intent":false,"sentiment_analysis":false,"operator_interrupt":false,"moderation_level":"basic","custom_banned_keywords":0,"industry_rules":false,"critical_alerts":false,"max_resolution":"720p preview","max_fps":24,"watermark":"standard","branding_level":"none","recording_minutes":0,"storage_gb":0,"data_retention_days":3,"analytics_level":"usage","csv_export":false,"analytics_api":false,"signed_webhook":false,"scheduled_reports":false,"budget_guard_level":"usage_alerts","support_response_hours":0,"onboarding_level":"self_service","early_access":false}'::jsonb,
    'Bắt đầu miễn phí', 'Không cần thanh toán', 'Dùng thử miễn phí', 1,
    TRUE, FALSE, FALSE, 10
),
(
    'day', 'Day', 'Một phiên livestream trọn vẹn, phù hợp flash sale, sự kiện và chiến dịch thử nghiệm.',
    49000, 49000, NULL, 0, 'day', 1,
    '[
      "Hiệu lực đủ 24 giờ",
      "01 AI KOL, 20 sản phẩm và 20 kịch bản",
      "05 lượt tạo kịch bản AI từ sản phẩm, giá, khuyến mãi và tệp khách hàng",
      "01 phiên tối đa 90 phút",
      "15 phút AI KOL và 100 phản hồi bằng giọng nói",
      "01 nền tảng hoặc RTMP thủ công khi tài khoản đủ điều kiện",
      "Đọc bình luận thật, nhận diện câu hỏi và gợi ý trả lời realtime",
      "Start, Pause, Resume, Stop, Emergency Stop và ngắt AI",
      "Kiểm duyệt realtime và 20 từ khóa cấm tùy chỉnh",
      "720p, product overlay và watermark nhỏ",
      "Ghi hình tối đa 30 phút, lưu trữ 01 GB",
      "Báo cáo thời lượng, bình luận, phản hồi AI và peak viewers"
    ]'::jsonb,
    '[
      {"title":"Một phiên trọn vẹn","items":["Hiệu lực đủ 24 giờ","01 phiên tối đa 90 phút","15 phút AI KOL và 100 phản hồi giọng nói"]},
      {"title":"Bán hàng realtime","items":["01 AI KOL, 20 sản phẩm và 20 kịch bản","05 lượt tạo kịch bản AI theo sản phẩm, giá, khuyến mãi và audience","Đọc bình luận thật, nhận diện câu hỏi và gợi ý phản hồi realtime"]},
      {"title":"Vận hành & an toàn","items":["01 nền tảng hoặc RTMP thủ công nếu đủ điều kiện","Start/Pause/Resume/Stop/Emergency Stop và ngắt AI","Kiểm duyệt realtime, 20 từ khóa cấm tùy chỉnh"]},
      {"title":"Đầu ra & báo cáo","items":["720p, product overlay, watermark nhỏ","Ghi hình 30 phút, 01 GB","Báo cáo thời lượng, bình luận, phản hồi AI và peak viewers"]}
    ]'::jsonb,
    '{"ai_hosts":1,"custom_voice_slots":0,"persona_versions":false,"products":20,"scripts":20,"script_generations":5,"csv_import":false,"ab_scripts":false,"approval_workflow":false,"members":1,"advanced_roles":false,"stream_sessions":1,"room_minutes":90,"max_session_minutes":90,"ai_kol_minutes":15,"voice_replies":100,"platform_connections":1,"concurrent_platforms":1,"manual_rtmp":true,"realtime_comments":true,"purchase_intent":false,"sentiment_analysis":false,"operator_interrupt":true,"moderation_level":"realtime","custom_banned_keywords":20,"industry_rules":false,"critical_alerts":false,"max_resolution":"720p","max_fps":24,"watermark":"small","branding_level":"product_overlay","recording_minutes":30,"storage_gb":1,"data_retention_days":1,"analytics_level":"session_summary","csv_export":false,"analytics_api":false,"signed_webhook":false,"scheduled_reports":false,"budget_guard_level":"usage_alerts","support_response_hours":0,"onboarding_level":"self_service","early_access":false}'::jsonb,
    'Một ngày linh hoạt', '49.000đ cho một phiên hoàn chỉnh', 'Chọn gói Day', 1,
    TRUE, FALSE, TRUE, 20
),
(
    'month', 'Month', 'Gói vận hành thường xuyên cho cửa hàng và đội bán hàng đang tăng trưởng.',
    999000, 1470000, 999000, 1, 'month', 1,
    '[
      "02 AI KOL với nhiều giọng và phong cách bán hàng tiếng Việt",
      "Persona, cách xưng hô, giọng điệu, từ khóa cấm và phiên bản cấu hình",
      "03 thành viên với vai trò Owner, Admin, Operator và Viewer",
      "200 sản phẩm/kịch bản",
      "60 lượt tạo kịch bản AI mỗi tháng",
      "30 phiên, 1.200 phút phòng, 360 phút AI KOL và 2.500 phản hồi giọng nói",
      "Lưu 02 kết nối nền tảng, phát 01 nền tảng tại một thời điểm",
      "Đọc, phân loại và ưu tiên bình luận có ý định mua cao",
      "Operator sửa, duyệt, bỏ qua hoặc ngắt phản hồi AI",
      "Kiểm duyệt nâng cao spam, PII, gian lận, claim sức khỏe và hàng hạn chế",
      "Không watermark; tùy chỉnh logo, màu, giá và CTA",
      "720p/24fps; có thể dùng 1080p bằng credit bổ sung",
      "05 giờ ghi hình, 10 GB và lưu dữ liệu 30 ngày",
      "Analytics đầy đủ và xuất CSV",
      "Cảnh báo quota, tự giảm chất lượng trước khi vượt ngân sách",
      "Hỗ trợ email/ticket trong 01 ngày làm việc"
    ]'::jsonb,
    '[
      {"title":"AI KOL & nội dung","items":["02 AI KOL, nhiều giọng và phong cách tiếng Việt","Persona, xưng hô, giọng điệu, từ khóa cấm và phiên bản cấu hình","200 sản phẩm/kịch bản, 60 lượt tạo kịch bản AI/tháng"]},
      {"title":"Đội ngũ & vận hành","items":["03 thành viên; Owner/Admin/Operator/Viewer","30 phiên, 1.200 phút phòng","360 phút AI KOL, 2.500 phản hồi giọng nói"]},
      {"title":"Tương tác & an toàn","items":["Đọc, phân loại và ưu tiên bình luận có ý định mua cao","Operator sửa/duyệt/bỏ qua/ngắt AI","Moderation nâng cao cho spam, PII, gian lận, health claims và hàng hạn chế"]},
      {"title":"Thương hiệu & phân tích","items":["Không watermark; logo, màu, giá và CTA","720p/24fps; 1080p bằng credit bổ sung","05 giờ ghi hình, 10 GB, dữ liệu 30 ngày","Analytics đầy đủ, CSV, cảnh báo quota và tự giảm chất lượng"]}
    ]'::jsonb,
    '{"ai_hosts":2,"custom_voice_slots":0,"persona_versions":true,"products":200,"scripts":200,"script_generations":60,"csv_import":false,"ab_scripts":false,"approval_workflow":false,"members":3,"advanced_roles":true,"stream_sessions":30,"room_minutes":1200,"max_session_minutes":0,"ai_kol_minutes":360,"voice_replies":2500,"platform_connections":2,"concurrent_platforms":1,"manual_rtmp":true,"realtime_comments":true,"purchase_intent":true,"sentiment_analysis":false,"operator_interrupt":true,"moderation_level":"advanced","custom_banned_keywords":200,"industry_rules":false,"critical_alerts":false,"max_resolution":"720p","max_fps":24,"watermark":"none","branding_level":"logo_colors_cta","recording_minutes":300,"storage_gb":10,"data_retention_days":30,"analytics_level":"full","csv_export":true,"analytics_api":false,"signed_webhook":false,"scheduled_reports":false,"budget_guard_level":"alerts_and_auto_downgrade","support_response_hours":8,"onboarding_level":"email_ticket","early_access":false}'::jsonb,
    'Phổ biến nhất', 'Tiết kiệm 471.000đ so với giá gốc', 'Chọn gói Month', 1,
    TRUE, TRUE, TRUE, 30
),
(
    'quarter', 'Quarter', 'Gói tăng trưởng đa chiến dịch với giới hạn cao hơn và vận hành đồng thời.',
    2700000, 4410000, 900000, 3, 'month', 3,
    '[
      "Toàn bộ quyền lợi Month với giới hạn cao hơn",
      "04 AI KOL",
      "08 thành viên với vai trò Content, Operator, Moderator và Viewer",
      "1.000 sản phẩm/kịch bản và nhập CSV",
      "240 lượt tạo kịch bản/quý, A/B phiên bản và luồng phê duyệt",
      "90 phiên, 4.500 phút phòng, 1.200 phút AI KOL và 8.000 phản hồi giọng nói",
      "05 kết nối, phát tối đa 02 nền tảng đồng thời",
      "Hàng đợi bình luận thông minh, ý định mua và cảm xúc realtime",
      "Luật moderation tùy chỉnh theo ngành, sản phẩm và KOL",
      "Full branding: logo, màu, intro/outro, overlay và product card",
      "20 giờ ghi hình, 30 GB và lưu dữ liệu 90 ngày",
      "So sánh phiên, KOL, chiến dịch và nền tảng",
      "Báo cáo tuần/tháng, CSV, Analytics API và signed webhook",
      "Ngân sách theo KOL/chiến dịch và auto top-up",
      "01 khe custom voice/BYOK có xác nhận quyền",
      "Priority support, onboarding và review phiên đầu"
    ]'::jsonb,
    '[
      {"title":"Quy mô tăng trưởng","items":["04 AI KOL, 08 thành viên","1.000 sản phẩm/kịch bản và nhập CSV","240 lượt tạo kịch bản/quý, A/B và approval workflow"]},
      {"title":"Livestream đa nền tảng","items":["90 phiên, 4.500 phút phòng","1.200 phút AI KOL, 8.000 phản hồi giọng nói","05 kết nối, tối đa 02 nền tảng đồng thời"]},
      {"title":"Tương tác & kiểm duyệt","items":["Hàng đợi thông minh, ý định mua và cảm xúc realtime","Luật moderation theo ngành/sản phẩm/KOL","Full branding: logo, màu, intro/outro, overlay và product card"]},
      {"title":"Dữ liệu & quản trị","items":["20 giờ ghi hình, 30 GB, dữ liệu 90 ngày","So sánh phiên/KOL/campaign/platform","Báo cáo tuần/tháng, CSV, Analytics API, signed webhook","Budget theo KOL/campaign, auto top-up, 01 custom voice/BYOK"]}
    ]'::jsonb,
    '{"ai_hosts":4,"custom_voice_slots":1,"persona_versions":true,"products":1000,"scripts":1000,"script_generations":240,"csv_import":true,"ab_scripts":true,"approval_workflow":true,"members":8,"advanced_roles":true,"stream_sessions":90,"room_minutes":4500,"max_session_minutes":0,"ai_kol_minutes":1200,"voice_replies":8000,"platform_connections":5,"concurrent_platforms":2,"manual_rtmp":true,"realtime_comments":true,"purchase_intent":true,"sentiment_analysis":true,"operator_interrupt":true,"moderation_level":"custom_industry","custom_banned_keywords":1000,"industry_rules":true,"critical_alerts":false,"max_resolution":"1080p","max_fps":24,"watermark":"none","branding_level":"full","recording_minutes":1200,"storage_gb":30,"data_retention_days":90,"analytics_level":"comparative","csv_export":true,"analytics_api":true,"signed_webhook":true,"scheduled_reports":true,"budget_guard_level":"campaign_allocation_auto_topup","support_response_hours":8,"onboarding_level":"priority_first_stream_review","early_access":false}'::jsonb,
    'Tăng trưởng', 'Tương đương 900.000đ/tháng', 'Chọn gói Quarter', 1,
    TRUE, FALSE, TRUE, 40
),
(
    'year', 'Year', 'Gói vận hành dài hạn với giới hạn lớn, quản trị sâu và hỗ trợ ưu tiên.',
    9990000, 17640000, 832500, 12, 'month', 12,
    '[
      "Khóa giá khuyến mãi đủ 12 tháng",
      "Toàn bộ quyền lợi premium của gói Quarter",
      "08 AI KOL và 15 thành viên với vai trò chi tiết",
      "5.000 sản phẩm/kịch bản và 1.200 lượt tạo kịch bản/năm",
      "360 phiên, 18.000 phút phòng, 5.000 phút AI KOL và 32.000 phản hồi giọng nói",
      "Credit linh hoạt trong phạm vi gói",
      "10 kết nối nền tảng, tối đa 02 nền tảng đồng thời",
      "Thư viện brand guideline, FAQ, lời chào, CTA và quy tắc bán hàng",
      "Moderation theo ngành, cảnh báo Critical và phê duyệt nhiều cấp",
      "80 giờ ghi hình, 100 GB, dữ liệu và analytics 12 tháng",
      "Báo cáo sâu về viewer, engagement, cost, latency, script và product",
      "Analytics API, signed webhook và báo cáo email tự động",
      "Budget Guard nâng cao: phân bổ, auto downgrade, auto lock và auto top-up",
      "02 khe custom voice/BYOK",
      "Onboarding đội ngũ, thiết lập nền tảng và review hiệu quả theo quý",
      "Priority support phản hồi ban đầu tối đa 04 giờ làm việc",
      "Truy cập sớm tính năng mới"
    ]'::jsonb,
    '[
      {"title":"Năng lực doanh nghiệp","items":["08 AI KOL, 15 thành viên","5.000 sản phẩm/kịch bản, 1.200 lượt tạo kịch bản/năm","Credit linh hoạt trong phạm vi gói"]},
      {"title":"Phát sóng quy mô lớn","items":["360 phiên, 18.000 phút phòng","5.000 phút AI KOL, 32.000 phản hồi giọng nói","10 kết nối, tối đa 02 nền tảng đồng thời"]},
      {"title":"Thương hiệu & an toàn","items":["Thư viện brand guideline/FAQ/lời chào/CTA/quy tắc bán hàng","Moderation theo ngành, Critical alerts và phê duyệt nhiều cấp","02 khe custom voice/BYOK"]},
      {"title":"Dữ liệu & đồng hành","items":["80 giờ ghi hình, 100 GB, dữ liệu/analytics 12 tháng","Analytics API, signed webhook, báo cáo email tự động","Budget Guard nâng cao","Onboarding đội ngũ, review theo quý, phản hồi tối đa 04 giờ làm việc"]}
    ]'::jsonb,
    '{"ai_hosts":8,"custom_voice_slots":2,"persona_versions":true,"products":5000,"scripts":5000,"script_generations":1200,"csv_import":true,"ab_scripts":true,"approval_workflow":true,"members":15,"advanced_roles":true,"stream_sessions":360,"room_minutes":18000,"max_session_minutes":0,"ai_kol_minutes":5000,"voice_replies":32000,"platform_connections":10,"concurrent_platforms":2,"manual_rtmp":true,"realtime_comments":true,"purchase_intent":true,"sentiment_analysis":true,"operator_interrupt":true,"moderation_level":"enterprise_critical","custom_banned_keywords":5000,"industry_rules":true,"critical_alerts":true,"max_resolution":"1080p","max_fps":24,"watermark":"none","branding_level":"brand_library_full","recording_minutes":4800,"storage_gb":100,"data_retention_days":365,"analytics_level":"deep","csv_export":true,"analytics_api":true,"signed_webhook":true,"scheduled_reports":true,"budget_guard_level":"advanced_allocation_downgrade_lock_topup","support_response_hours":4,"onboarding_level":"team_platform_quarterly_review","early_access":true}'::jsonb,
    'Giá trị tốt nhất', 'Tiết kiệm 7.650.000đ; thấp hơn 810.000đ so với 04 gói Quarter', 'Chọn gói Year', 1,
    TRUE, FALSE, TRUE, 50
)
ON CONFLICT (code) DO UPDATE SET
    name = EXCLUDED.name,
    description = EXCLUDED.description,
    amount_vnd = EXCLUDED.amount_vnd,
    original_amount_vnd = EXCLUDED.original_amount_vnd,
    monthly_equivalent_vnd = EXCLUDED.monthly_equivalent_vnd,
    billing_period_months = EXCLUDED.billing_period_months,
    billing_period_unit = EXCLUDED.billing_period_unit,
    billing_period_count = EXCLUDED.billing_period_count,
    features = EXCLUDED.features,
    benefit_groups = EXCLUDED.benefit_groups,
    entitlements = EXCLUDED.entitlements,
    badge = EXCLUDED.badge,
    value_note = EXCLUDED.value_note,
    cta_label = EXCLUDED.cta_label,
    catalog_version = EXCLUDED.catalog_version,
    is_active = EXCLUDED.is_active,
    is_featured = EXCLUDED.is_featured,
    checkout_enabled = EXCLUDED.checkout_enabled,
    sort_order = EXCLUDED.sort_order;

ALTER TABLE customer_subscriptions
    ADD COLUMN plan_code_snapshot VARCHAR(50) NOT NULL DEFAULT '',
    ADD COLUMN plan_catalog_version INTEGER NOT NULL DEFAULT 1,
    ADD COLUMN plan_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb,
    ADD COLUMN entitlements_snapshot JSONB NOT NULL DEFAULT '{}'::jsonb;

UPDATE customer_subscriptions cs
SET
    plan_code_snapshot = sp.code,
    plan_catalog_version = sp.catalog_version,
    plan_snapshot = jsonb_build_object(
        'code', sp.code,
        'name', sp.name,
        'amount_vnd', sp.amount_vnd,
        'original_amount_vnd', sp.original_amount_vnd,
        'billing_period_unit', sp.billing_period_unit,
        'billing_period_count', sp.billing_period_count
    ),
    entitlements_snapshot = sp.entitlements
FROM service_plans sp
WHERE sp.id = cs.plan_id;

ALTER TABLE customer_subscriptions
    ADD CONSTRAINT customer_subscriptions_plan_snapshot_object_check
        CHECK (jsonb_typeof(plan_snapshot) = 'object'),
    ADD CONSTRAINT customer_subscriptions_entitlements_snapshot_object_check
        CHECK (jsonb_typeof(entitlements_snapshot) = 'object'),
    ADD CONSTRAINT customer_subscriptions_catalog_version_check
        CHECK (plan_catalog_version > 0);

CREATE TABLE subscription_entitlement_counters (
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    entitlement_key VARCHAR(80) NOT NULL REFERENCES plan_entitlement_definitions(key) ON DELETE RESTRICT,
    period_start TIMESTAMPTZ NOT NULL,
    period_end TIMESTAMPTZ NOT NULL,
    plan_code VARCHAR(50) NOT NULL,
    plan_catalog_version INTEGER NOT NULL,
    limit_quantity BIGINT NOT NULL,
    used_quantity BIGINT NOT NULL DEFAULT 0,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    PRIMARY KEY (tenant_id, entitlement_key, period_start),
    CONSTRAINT subscription_entitlement_counter_limit_check CHECK (limit_quantity >= 0),
    CONSTRAINT subscription_entitlement_counter_quantity_check CHECK (used_quantity >= 0),
    CONSTRAINT subscription_entitlement_counter_plan_version_check CHECK (plan_catalog_version > 0),
    CONSTRAINT subscription_entitlement_counter_period_check CHECK (period_end > period_start)
);

CREATE INDEX idx_subscription_entitlement_counters_active
    ON subscription_entitlement_counters (tenant_id, period_end, entitlement_key);

ALTER TABLE subscription_entitlement_counters ENABLE ROW LEVEL SECURITY;

CREATE POLICY subscription_entitlement_counters_tenant_isolation
ON subscription_entitlement_counters
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);

CREATE TABLE subscription_entitlement_events (
    id UUID PRIMARY KEY DEFAULT gen_random_uuid(),
    tenant_id UUID NOT NULL REFERENCES tenants(id) ON DELETE CASCADE,
    entitlement_key VARCHAR(80) NOT NULL REFERENCES plan_entitlement_definitions(key) ON DELETE RESTRICT,
    event_key VARCHAR(128) NOT NULL,
    requested_quantity BIGINT NOT NULL,
    plan_code VARCHAR(50) NOT NULL DEFAULT '',
    plan_catalog_version INTEGER NOT NULL DEFAULT 1,
    limit_quantity BIGINT NOT NULL DEFAULT 0,
    allowed BOOLEAN NOT NULL DEFAULT FALSE,
    used_after BIGINT NOT NULL DEFAULT 0,
    period_start TIMESTAMPTZ,
    period_end TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT CURRENT_TIMESTAMP,
    UNIQUE (tenant_id, entitlement_key, event_key),
    CONSTRAINT subscription_entitlement_event_quantity_check CHECK (requested_quantity > 0),
    CONSTRAINT subscription_entitlement_event_limit_check CHECK (limit_quantity >= 0),
    CONSTRAINT subscription_entitlement_event_used_check CHECK (used_after >= 0),
    CONSTRAINT subscription_entitlement_event_plan_version_check CHECK (plan_catalog_version > 0),
    CONSTRAINT subscription_entitlement_event_period_check CHECK (
        period_start IS NULL OR period_end IS NULL OR period_end > period_start
    )
);

CREATE INDEX idx_subscription_entitlement_events_tenant_created
    ON subscription_entitlement_events (tenant_id, created_at DESC);

ALTER TABLE subscription_entitlement_events ENABLE ROW LEVEL SECURITY;

CREATE POLICY subscription_entitlement_events_tenant_isolation
ON subscription_entitlement_events
    USING (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid)
    WITH CHECK (tenant_id = NULLIF(current_setting('app.current_tenant', true), '')::uuid);
