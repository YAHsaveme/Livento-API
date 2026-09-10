with Diagram(
    "LIVENTO - AWS MVP tiết kiệm và bảo mật tối thiểu",
    filename="livento-aws-mvp-cost-optimized",
    show=False,
    direction="LR",
    graph_attr={
        "bgcolor": "#F8FAFC",
        "pad": "0.4",
        "nodesep": "0.7",
        "ranksep": "1.0",
        "splines": "spline",
        "fontname": "Arial",
        "fontsize": "18",
    },
    node_attr={
        "fontname": "Arial",
        "fontsize": "10",
        "fontcolor": "#172033",
    },
    edge_attr={
        "fontname": "Arial",
        "fontsize": "8",
        "color": "#64748B",
        "fontcolor": "#475569",
    },
):
    users = Users("Khách hàng LIVENTO\nWeb và mobile")

    with Cluster("Edge miễn phí"):
        cloudflare = Cloudflare(
            "Cloudflare Free\nDNS + Pages + CDN\nDDoS + WAF + rate limit"
        )

    with Cluster("AWS ap-northeast-2 (Seoul)"):
        cognito = Cognito("Cognito\nĐăng nhập + MFA + JWT")
        acm = ACM("ACM\nTLS cho ALB")
        s3 = S3("S3 riêng tư\nMedia + artifact + backup")
        parameters = SystemsManagerParameterStore(
            "SSM Parameter Store Standard\nSecureString theo service"
        )
        cloudwatch = Cloudwatch("CloudWatch\nLog + metric + alarm")

        with Cluster("VPC 10.0.0.0/16 | 2 public subnet | Không NAT Gateway"):
            igw = IGW("Internet Gateway\nChỉ dùng cho egress")
            alb = ALB(
                "Public ALB\nHTTPS + health + path routing\nSG chỉ nhận Cloudflare:443"
            )

            with Cluster("Public subnet A | ap-northeast-2a"):
                spot_host = EC2SpotInstance(
                    "1 EC2 Spot ARM64\nASG min=1, desired=1, max=2\nKhông mở SSH"
                )
                apps = ECS(
                    "ECS trên EC2 Spot\n11 Go services stateless\nPorts 8001-8011"
                )
                burst = Fargate(
                    "Fargate Spot\nRender + export + backfill\nScale về 0"
                )

            with Cluster("Public subnet B | ap-northeast-2b"):
                data_host = EC2Instance(
                    "1 EC2 On-Demand ARM64\nKafka + ClickHouse + Redis\nEBS gp3 mã hóa"
                )
                database = RDSPostgresqlInstance(
                    "RDS PostgreSQL Single-AZ\ndb.t4g.small + gp3\nPubliclyAccessible=false"
                )

    external = Server(
        "Dịch vụ ngoài AWS\nLiveKit Cloud | AI Runtime\nTikTok LIVE API"
    )
    docker_hub = Docker(
        "Docker Hub public\nARM64 + pin digest\nscan + sign"
    )

    users >> Edge(label="livento.vn") >> cloudflare
    cloudflare >> Edge(label="HTTPS 443") >> alb
    users >> Edge(label="OIDC") >> cognito
    cognito >> Edge(style="dashed", label="JWT") >> apps
    acm >> Edge(style="dashed", label="TLS") >> alb

    alb >> Edge(label="SG ALB -> SG app") >> apps
    spot_host >> apps
    apps >> Edge(style="dashed", label="job chịu gián đoạn") >> burst

    apps >> Edge(label="5432") >> database
    apps >> Edge(label="6379 / 9092 / 8123 / 9000") >> data_host
    apps >> Edge(label="HTTPS") >> s3
    apps >> Edge(label="HTTPS / WSS") >> external

    igw >> Edge(style="dotted", label="0.0.0.0/0 egress") >> [spot_host, data_host]
    parameters >> Edge(style="dashed", label="task role tối thiểu") >> apps
    docker_hub >> Edge(style="dashed", label="pull theo digest") >> spot_host
    [apps, data_host] >> Edge(style="dashed") >> cloudwatch
