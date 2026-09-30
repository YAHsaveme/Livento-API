DROP TABLE IF EXISTS ai_runtime_terminal_events;
DROP TABLE IF EXISTS ai_runtime_terminal_outcomes;
DROP FUNCTION IF EXISTS ai_runtime_terminal_events_append_only();
DROP FUNCTION IF EXISTS ai_runtime_terminal_outcomes_guard();
DROP FUNCTION IF EXISTS ai_runtime_terminal_bind(TEXT, TEXT);
