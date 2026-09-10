# Danh mục hợp đồng AI

Sinh từ 4 OpenAPI trong AI repository, chỉ đọc. Đây là kiểm kê hợp đồng, không phải bằng chứng chạy AI thật. Backend public được đưa vào catalog vận hành; các engine riêng được gọi qua AI backend hoặc facade tenant hiện hữu. Không nhân bản model/inference vào Livento.

| Dịch vụ | Phương thức và đường dẫn | Operation ID | Tích hợp |
|---|---|---|---|
| backend_service | `GET /api/v1/admin/config` | `admin_config_api_v1_admin_config_get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `GET /api/v1/admin/health` | `admin_health_api_v1_admin_health_get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `GET /api/v1/avatars` | `avatars_list_api_v1_avatars_get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/avatars` | `avatars_create_api_v1_avatars_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `DELETE /api/v1/avatars/{avatar_id}` | `avatars_delete_api_v1_avatars__avatar_id__delete` | Livento operator catalog + tenant facades where applicable |
| backend_service | `GET /api/v1/avatars/{avatar_id}` | `avatars_get_api_v1_avatars__avatar_id__get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `PUT /api/v1/avatars/{avatar_id}` | `avatars_put_api_v1_avatars__avatar_id__put` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/avatars/{avatar_id}/idle/regenerate` | `avatars_idle_regenerate_api_v1_avatars__avatar_id__idle_regenerate_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `GET /api/v1/engines` | `engines_status_api_v1_engines_get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/engines/llm` | `swap_llm_api_v1_engines_llm_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/engines/tts` | `swap_tts_api_v1_engines_tts_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/engines/tts/preset` | `set_tts_preset_api_v1_engines_tts_preset_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/engines/tts/preview` | `preview_tts_api_v1_engines_tts_preview_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `GET /api/v1/entities` | `entities_list_api_v1_entities_get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/entities/suggestions` | `entities_suggestions_api_v1_entities_suggestions_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `DELETE /api/v1/entities/{entity_id}` | `entities_delete_api_v1_entities__entity_id__delete` | Livento operator catalog + tenant facades where applicable |
| backend_service | `GET /api/v1/entities/{entity_id}` | `entities_get_api_v1_entities__entity_id__get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `PUT /api/v1/entities/{entity_id}` | `entities_put_api_v1_entities__entity_id__put` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/entities/{entity_id}/render-preview` | `entities_render_preview_api_v1_entities__entity_id__render_preview_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/media/livekit/room/{session_id}` | `media_livekit_room_api_v1_media_livekit_room__session_id__post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets` | `create_script_set_api_v1_script_sets_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `GET /api/v1/script-sets/{set_id}` | `get_script_set_api_v1_script_sets__set_id__get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `PATCH /api/v1/script-sets/{set_id}` | `patch_script_set_api_v1_script_sets__set_id__patch` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets/{set_id}/approve-batch` | `approve_batch_api_v1_script_sets__set_id__approve_batch_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets/{set_id}/generate-batch` | `generate_batch_api_v1_script_sets__set_id__generate_batch_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `GET /api/v1/script-sets/{set_id}/generation-batches/{batch_id}` | `get_generation_batch_api_v1_script_sets__set_id__generation_batches__batch_id__get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets/{set_id}/generation-batches/{batch_id}/cancel` | `cancel_generation_batch_api_v1_script_sets__set_id__generation_batches__batch_id__cancel_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `GET /api/v1/script-sets/{set_id}/generation-batches/{batch_id}/events` | `generation_batch_events_api_v1_script_sets__set_id__generation_batches__batch_id__events_get` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets/{set_id}/products/{product_id}/approve` | `approve_product_api_v1_script_sets__set_id__products__product_id__approve_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `PUT /api/v1/script-sets/{set_id}/products/{product_id}/draft` | `put_draft_api_v1_script_sets__set_id__products__product_id__draft_put` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets/{set_id}/products/{product_id}/fix` | `fix_product_api_v1_script_sets__set_id__products__product_id__fix_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets/{set_id}/products/{product_id}/generate` | `generate_product_api_v1_script_sets__set_id__products__product_id__generate_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets/{set_id}/products/{product_id}/generation-preview` | `product_generation_preview_api_v1_script_sets__set_id__products__product_id__generation_preview_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets/{set_id}/products/{product_id}/segments/{segment_index}/regenerate` | `regenerate_segment_api_v1_script_sets__set_id__products__product_id__segments__segment_index__regenerate_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/script-sets/{set_id}/products/{product_id}/submit` | `submit_for_gate_api_v1_script_sets__set_id__products__product_id__submit_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/sessions` | `sessions_start_api_v1_sessions_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/sessions/{session_id}/attach` | `sessions_attach_api_v1_sessions__session_id__attach_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `PATCH /api/v1/sessions/{session_id}/config` | `sessions_config_api_v1_sessions__session_id__config_patch` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/sessions/{session_id}/events` | `sessions_events_api_v1_sessions__session_id__events_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/sessions/{session_id}/interrupt` | `sessions_interrupt_api_v1_sessions__session_id__interrupt_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/sessions/{session_id}/plan/create` | `sessions_plan_create_api_v1_sessions__session_id__plan_create_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/sessions/{session_id}/say` | `sessions_say_api_v1_sessions__session_id__say_post` | Livento operator catalog + tenant facades where applicable |
| backend_service | `PUT /api/v1/sessions/{session_id}/script-set` | `sessions_bind_script_set_api_v1_sessions__session_id__script_set_put` | Livento operator catalog + tenant facades where applicable |
| backend_service | `POST /api/v1/sessions/{session_id}/stop` | `sessions_stop_api_v1_sessions__session_id__stop_post` | Livento operator catalog + tenant facades where applicable |
| avatar_service | `GET /v1/avatars` | `list_avatars_v1_avatars_get` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| avatar_service | `POST /v1/sessions` | `create_session_v1_sessions_post` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| avatar_service | `GET /v1/sessions/{session_id}` | `session_status_v1_sessions__session_id__get` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| avatar_service | `POST /v1/sessions/{session_id}/interrupt` | `interrupt_session_v1_sessions__session_id__interrupt_post` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| avatar_service | `POST /v1/sessions/{session_id}/stop` | `stop_session_v1_sessions__session_id__stop_post` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| tts_service | `GET /v1/audio/capabilities` | `audio_capabilities_v1_audio_capabilities_get` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| tts_service | `GET /v1/audio/metrics` | `audio_metrics_v1_audio_metrics_get` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| tts_service | `POST /v1/audio/speech` | `synthesize_v1_audio_speech_post` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| tts_service | `POST /v1/speech` | `synthesize_v1_speech_post` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| tts_service | `GET /v1/speech/formats` | `list_formats_v1_speech_formats_get` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| tts_service | `GET /v1/voices` | `list_voices_v1_voices_get` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| tts_service | `POST /v1/voices` | `create_voice_profile_v1_voices_post` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| tts_service | `DELETE /v1/voices/{voice_profile_id}` | `delete_voice_profile_v1_voices__voice_profile_id__delete` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| tts_service | `GET /v1/voices/{voice_profile_id}` | `get_voice_profile_v1_voices__voice_profile_id__get` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| llm_service | `POST /v1/chat/completions` | `chat_completions_v1_chat_completions_post` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
| llm_service | `GET /v1/models` | `list_models_v1_models_get` | Private AI provider contract; invoked by AI backend, never exposed with provider credentials to browser |
