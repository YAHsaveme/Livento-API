# AWS IaC decisions pending security-owner review

Trivy 0.74.0 reported five HIGH/CRITICAL findings on release candidate
c22f80f573a652ab6c3ec353c67c09c666d33c92. The pinned-bundle rerun after
disabling automatic public IPv4 assignment on both public subnets removed the
two AWS-0164 findings. ECS instances and the secure data node explicitly
request their public IPs, with ingress controlled by their security groups.
Subnet routes and the ALB subnet selection are preserved. The owner should
verify the subnet attribute change in the Terraform plan.

The rerun exited 1 with these three open findings. Each requires a separate
security-owner disposition before release. Any accepted exception must name
the exact resource, approver, expiry and review date. Existing path-wide
exceptions expired on 2026-11-24.

| Finding and scope | Current controls and decision |
| --- | --- |
| AWS-0053 HIGH, `aws_lb.api` | Internet-facing origin for Cloudflare. The ALB allows HTTPS from Cloudflare CIDRs, enforces a current TLS policy and serves a fixed 404 by default. ECS routes require an origin verification header. Confirm continued use of this public origin or commission a private origin migration with Cloudflare connectivity validated end to end. |
| AWS-0104 CRITICAL, `aws_vpc_security_group_egress_rule.app_https` | IPv4 egress to any destination is limited to TCP 443. App ingress is limited to the ALB and ECS peers. The rule supports AWS control-plane APIs, image retrieval and external providers with changing destinations. These controls leave arbitrary outbound HTTPS possible. Approve a time-boxed decision for this rule or commission managed egress with verified AWS, registry and provider connectivity. |
| AWS-0132 HIGH, `aws_s3_bucket_server_side_encryption_configuration.access_logs` | The bucket receives ALB access logs. AWS supports SSE-S3 for this delivery path. The bucket blocks public access, enforces bucket ownership and TLS, restricts log writes to the ELB delivery principal with source account and ARN conditions, expires logs after 90 days, and has Terraform destroy protection. Approve SSE-S3 for this resource alone or commission a different log delivery architecture. Keep customer-managed key checks on other buckets. |

[AWS ALB access log destination requirements](https://docs.aws.amazon.com/elasticloadbalancing/latest/application/enable-access-logging.html)
