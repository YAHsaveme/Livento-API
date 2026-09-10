async (page) => {
  const plans = [
    {
      id: "00000000-0000-0000-0000-000000000001",
      code: "free",
      name: "Free",
      description: "Thử KOL AI trong môi trường mô phỏng trước khi phát thật.",
      amount_vnd: 0,
      original_amount_vnd: 0,
      discount_amount_vnd: 0,
      discount_percent: 0,
      billing_period_months: 0,
      billing_period_unit: "trial",
      billing_period_count: 1,
      badge: "Khám phá",
      value_note: "Bắt đầu miễn phí, không cần thẻ.",
      cta_label: "Dùng thử miễn phí",
      featured: false,
      checkout_enabled: false
    },
    {
      id: "00000000-0000-0000-0000-000000000002",
      code: "day",
      name: "Day",
      description: "Một phiên livestream trọn vẹn cho flash sale hoặc sự kiện.",
      amount_vnd: 49000,
      original_amount_vnd: 49000,
      discount_amount_vnd: 0,
      discount_percent: 0,
      billing_period_months: 0,
      billing_period_unit: "day",
      billing_period_count: 1,
      badge: "Theo sự kiện",
      value_note: "Chi phí gọn cho một chiến dịch trong 24 giờ.",
      cta_label: "Chọn gói Day",
      featured: false,
      checkout_enabled: true
    },
    {
      id: "00000000-0000-0000-0000-000000000003",
      code: "month",
      name: "Month",
      description: "Vận hành thường xuyên cho cửa hàng và đội bán hàng tăng trưởng.",
      amount_vnd: 999000,
      original_amount_vnd: 1470000,
      monthly_equivalent_vnd: 999000,
      discount_amount_vnd: 471000,
      discount_percent: 32.04,
      billing_period_months: 1,
      billing_period_unit: "month",
      billing_period_count: 1,
      badge: "Phổ biến nhất",
      value_note: "Đủ năng lực để biến livestream thành kênh bán hàng thường xuyên.",
      cta_label: "Chọn gói Month",
      featured: true,
      checkout_enabled: true
    },
    {
      id: "00000000-0000-0000-0000-000000000004",
      code: "quarter",
      name: "Quarter",
      description: "Tăng trưởng đa chiến dịch với giới hạn cao và vận hành đồng thời.",
      amount_vnd: 2700000,
      original_amount_vnd: 4410000,
      monthly_equivalent_vnd: 900000,
      discount_amount_vnd: 1710000,
      discount_percent: 38.78,
      billing_period_months: 3,
      billing_period_unit: "month",
      billing_period_count: 3,
      badge: "Tối ưu tăng trưởng",
      value_note: "Tiết kiệm hơn khi chạy nhiều chiến dịch trong quý.",
      cta_label: "Chọn gói Quarter",
      featured: false,
      checkout_enabled: true
    },
    {
      id: "00000000-0000-0000-0000-000000000005",
      code: "year",
      name: "Year",
      description: "Vận hành dài hạn với quản trị sâu và hỗ trợ ưu tiên.",
      amount_vnd: 9990000,
      original_amount_vnd: 17640000,
      monthly_equivalent_vnd: 832500,
      discount_amount_vnd: 7650000,
      discount_percent: 43.37,
      billing_period_months: 12,
      billing_period_unit: "month",
      billing_period_count: 12,
      badge: "Giá trị cao nhất",
      value_note: "Tiết kiệm 7,65 triệu đồng so với giá gốc.",
      cta_label: "Chọn gói Year",
      featured: false,
      checkout_enabled: true
    }
  ];

  const limits = {
    free: [1, 5, 5, 0],
    day: [1, 20, 15, 1],
    month: [2, 200, 360, 2],
    quarter: [4, 1000, 1200, 5],
    year: [8, 5000, 5000, 10]
  };
  const benefitGroups = [
    {
      title: "KOL AI & nội dung",
      items: [
        "KOL AI tương tác theo kịch bản và dữ liệu sản phẩm",
        "Giọng nói tự nhiên, phản hồi khách hàng theo thời gian thực"
      ]
    },
    {
      title: "Vận hành & an toàn",
      items: [
        "Studio điều hành, can thiệp của operator và nhật ký phiên",
        "Kiểm duyệt bình luận, từ khóa cấm và Budget Guard"
      ]
    }
  ];
  const definitions = [
    ["ai_hosts", "ai", "Số KOL AI", "Số nhân vật AI có thể quản lý.", "integer", "KOL"],
    ["products", "content", "Sản phẩm", "Số sản phẩm trong catalog.", "integer", "sản phẩm"],
    ["ai_kol_minutes", "stream", "Phút KOL AI", "Hạn mức phát hình AI trong chu kỳ.", "integer", "phút"],
    ["platform_connections", "platform", "Kết nối nền tảng", "Số kết nối mạng xã hội.", "integer", "kết nối"],
    ["realtime_comments", "engagement", "Bình luận realtime", "Đọc và phản hồi bình luận trực tiếp.", "boolean", ""],
    ["analytics_api", "analytics", "Analytics API", "API dữ liệu phân tích cho hệ thống ngoài.", "boolean", ""],
    ["support_response_hours", "support", "SLA hỗ trợ", "Thời gian phản hồi hỗ trợ mục tiêu.", "integer", "giờ"]
  ].map(([key, group_key, label, description, value_type, unit]) => ({
    key,
    group_key,
    label,
    description,
    value_type,
    unit,
    enforcement_mode: key === "analytics_api" ? "configuration" : "quota"
  }));

  for (const plan of plans) {
    const [aiHosts, products, aiMinutes, connections] = limits[plan.code];
    plan.features = benefitGroups.flatMap((group) => group.items);
    plan.benefit_groups = benefitGroups;
    plan.entitlements = {
      ai_hosts: aiHosts,
      products,
      ai_kol_minutes: aiMinutes,
      platform_connections: connections,
      realtime_comments: plan.code !== "free",
      analytics_api: plan.code === "quarter" || plan.code === "year",
      support_response_hours: plan.code === "year" ? 4 : plan.code === "month" || plan.code === "quarter" ? 8 : 0
    };
    plan.catalog_version = 1;
  }

  await page.route("**/api/v1/customer/plans/catalog", async (route) => {
    await route.fulfill({
      status: 200,
      contentType: "application/json",
      body: JSON.stringify({ plans, entitlements: definitions })
    });
  });
}
