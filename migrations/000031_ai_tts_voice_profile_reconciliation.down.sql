DROP POLICY IF EXISTS ai_tts_voice_profile_operations_tenant_isolation
    ON ai_tts_voice_profile_operations;
DROP TRIGGER IF EXISTS trg_ai_tts_voice_profile_operations_updated_at
    ON ai_tts_voice_profile_operations;
DROP TABLE IF EXISTS ai_tts_voice_profile_operations;
