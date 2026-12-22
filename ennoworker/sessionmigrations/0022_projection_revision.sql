-- Per-session projection mutation counter. The startup Rebuild skips a session
-- whose counter is unchanged since its last build, so a cold start no longer
-- rescans every session's full history. A rowid watermark is NOT safe here:
-- attention_items is updated in place (status/resolved_at, reopen clears them),
-- model_calls backfills tokens in a later UPDATE, and artifacts rows are deleted
-- outside cascade -- none of which moves MAX(rowid). AFTER INSERT/UPDATE/DELETE
-- triggers on every projection source table catch all three, without touching
-- any write path. The source-table list must stay equal to projection/rebuild.go
-- ownerTables plus model_calls (a test pins this).
ALTER TABLE session_store_metadata ADD COLUMN projection_revision INTEGER NOT NULL DEFAULT 0;

CREATE TRIGGER IF NOT EXISTS projection_rev_agent_runs_ins AFTER INSERT ON agent_runs BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_agent_runs_upd AFTER UPDATE ON agent_runs BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_agent_runs_del AFTER DELETE ON agent_runs BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_messages_ins AFTER INSERT ON messages BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_messages_upd AFTER UPDATE ON messages BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_messages_del AFTER DELETE ON messages BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_context_compactions_ins AFTER INSERT ON context_compactions BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_context_compactions_upd AFTER UPDATE ON context_compactions BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_context_compactions_del AFTER DELETE ON context_compactions BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_tool_approval_requests_ins AFTER INSERT ON tool_approval_requests BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_tool_approval_requests_upd AFTER UPDATE ON tool_approval_requests BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_tool_approval_requests_del AFTER DELETE ON tool_approval_requests BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_standing_approvals_ins AFTER INSERT ON standing_approvals BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_standing_approvals_upd AFTER UPDATE ON standing_approvals BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_standing_approvals_del AFTER DELETE ON standing_approvals BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_groups_ins AFTER INSERT ON delegation_groups BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_groups_upd AFTER UPDATE ON delegation_groups BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_groups_del AFTER DELETE ON delegation_groups BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_items_ins AFTER INSERT ON delegation_items BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_items_upd AFTER UPDATE ON delegation_items BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_items_del AFTER DELETE ON delegation_items BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_handles_ins AFTER INSERT ON delegation_handles BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_handles_upd AFTER UPDATE ON delegation_handles BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_handles_del AFTER DELETE ON delegation_handles BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_approval_requests_ins AFTER INSERT ON delegation_approval_requests BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_approval_requests_upd AFTER UPDATE ON delegation_approval_requests BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_delegation_approval_requests_del AFTER DELETE ON delegation_approval_requests BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_attention_items_ins AFTER INSERT ON attention_items BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_attention_items_upd AFTER UPDATE ON attention_items BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_attention_items_del AFTER DELETE ON attention_items BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_artifacts_ins AFTER INSERT ON artifacts BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_artifacts_upd AFTER UPDATE ON artifacts BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_artifacts_del AFTER DELETE ON artifacts BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_run_agent_flow_ins AFTER INSERT ON run_agent_flow BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_run_agent_flow_upd AFTER UPDATE ON run_agent_flow BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_run_agent_flow_del AFTER DELETE ON run_agent_flow BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_mcp_requests_ins AFTER INSERT ON mcp_requests BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_mcp_requests_upd AFTER UPDATE ON mcp_requests BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_mcp_requests_del AFTER DELETE ON mcp_requests BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_model_calls_ins AFTER INSERT ON model_calls BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_model_calls_upd AFTER UPDATE ON model_calls BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
CREATE TRIGGER IF NOT EXISTS projection_rev_model_calls_del AFTER DELETE ON model_calls BEGIN
  UPDATE session_store_metadata SET projection_revision = projection_revision + 1 WHERE singleton = 1;
END;
