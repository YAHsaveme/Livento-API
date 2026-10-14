-- Keep the dedicated NOLOGIN role: a separately provisioned login may still be a member.
DROP TABLE IF EXISTS platform_authoring_policy_history;
DROP TABLE IF EXISTS platform_authoring_policy;
