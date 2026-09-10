data "aws_iam_policy_document" "livekit_recording_trust" {
  count = var.enable_livekit_recording_role ? 1 : 0

  statement {
    sid     = "LiveKitEgressAssumeRole"
    effect  = "Allow"
    actions = ["sts:AssumeRole"]

    principals {
      type        = "AWS"
      identifiers = [var.livekit_egress_principal_arn]
    }

    condition {
      test     = "StringEquals"
      variable = "sts:ExternalId"
      values   = [var.livekit_egress_external_id]
    }
  }
}

resource "aws_iam_role" "livekit_recording" {
  count = var.enable_livekit_recording_role ? 1 : 0

  name                 = substr("${var.project_name}-${var.environment}-livekit-recording", 0, 64)
  description          = "Cross-account role used only by reviewed LiveKit Egress recording uploads"
  assume_role_policy   = data.aws_iam_policy_document.livekit_recording_trust[0].json
  max_session_duration = 43200
  permissions_boundary = var.permissions_boundary_arn

  tags = merge(var.tags, { RolePurpose = "livekit-recording-upload" })

  lifecycle {
    prevent_destroy = true
  }
}

data "aws_iam_policy_document" "livekit_recording" {
  count = var.enable_livekit_recording_role ? 1 : 0

  statement {
    sid    = "WriteManagedRecordingObjects"
    effect = "Allow"
    actions = [
      "s3:AbortMultipartUpload",
      "s3:ListMultipartUploadParts",
      "s3:PutObject",
    ]
    resources = ["${var.media_bucket_arn}/recordings/*"]
  }

  statement {
    sid    = "EncryptManagedRecordingObjects"
    effect = "Allow"
    actions = [
      "kms:Decrypt",
      "kms:GenerateDataKey",
    ]
    resources = [var.kms_key_arn]

    condition {
      test     = "StringEquals"
      variable = "kms:ViaService"
      values   = ["s3.${var.aws_region}.amazonaws.com"]
    }

    condition {
      test     = "ArnLike"
      variable = "kms:EncryptionContext:aws:s3:arn"
      values   = ["${var.media_bucket_arn}/recordings/*"]
    }
  }
}

resource "aws_iam_role_policy" "livekit_recording" {
  count = var.enable_livekit_recording_role ? 1 : 0

  name   = "managed-recording-upload"
  role   = aws_iam_role.livekit_recording[0].id
  policy = data.aws_iam_policy_document.livekit_recording[0].json
}
