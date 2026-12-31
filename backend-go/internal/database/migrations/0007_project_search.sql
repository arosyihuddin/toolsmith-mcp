-- Memory entries get a title and a status, parsed from a header in their
-- text (see brain/memory-format.ts), so Brain events stay compatible.
ALTER TABLE `brain_memory` ADD `title` text DEFAULT '' NOT NULL;
--> statement-breakpoint
ALTER TABLE `brain_memory` ADD `status` text DEFAULT 'active' NOT NULL;
--> statement-breakpoint
UPDATE `brain_memory` SET `title` = CASE WHEN length(trim(ltrim(substr(content, 1, instr(content || char(10), char(10)) - 1), '#>*- '))) > 100 THEN rtrim(substr(trim(ltrim(substr(content, 1, instr(content || char(10), char(10)) - 1), '#>*- ')), 1, 99)) || '…' ELSE trim(ltrim(substr(content, 1, instr(content || char(10), char(10)) - 1), '#>*- ')) END;
--> statement-breakpoint
-- Full-text search over what agents leave in a project: memory, handoffs,
-- todos and the summary. Kept in step by triggers, so every write path
-- (MCP tools, dashboard, Brain sync) is indexed without code changes.
-- Insert triggers clear the old row first: INSERT OR REPLACE removes the
-- previous row without firing the delete trigger.
CREATE VIRTUAL TABLE `project_search` USING fts5(
	project UNINDEXED,
	kind UNINDEXED,
	ref UNINDEXED,
	state UNINDEXED,
	title,
	body,
	tokenize = 'unicode61 remove_diacritics 2'
);
--> statement-breakpoint
CREATE TRIGGER `project_search_memory_ai` AFTER INSERT ON `brain_memory` BEGIN
	DELETE FROM project_search WHERE project = new.project AND ref = new.id AND kind IN ('decision', 'knowledge');
	INSERT INTO project_search(project, kind, ref, state, title, body) VALUES (new.project, new.kind, new.id, new.status, new.title, new.content);
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_memory_au` AFTER UPDATE ON `brain_memory` BEGIN
	DELETE FROM project_search WHERE project = old.project AND ref = old.id AND kind IN ('decision', 'knowledge');
	INSERT INTO project_search(project, kind, ref, state, title, body) VALUES (new.project, new.kind, new.id, new.status, new.title, new.content);
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_memory_ad` AFTER DELETE ON `brain_memory` BEGIN
	DELETE FROM project_search WHERE project = old.project AND ref = old.id AND kind IN ('decision', 'knowledge');
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_handoff_ai` AFTER INSERT ON `project_notes` BEGIN
	DELETE FROM project_search WHERE ref = new.id AND kind = 'handoff';
	INSERT INTO project_search(project, kind, ref, state, title, body) VALUES (new.project_id, 'handoff', new.id, new.kind, substr(trim(ltrim(substr(new.summary, 1, instr(new.summary || char(10), char(10)) - 1), '#>*- ')), 1, 200), new.summary || char(10) || new.done || char(10) || new.next || char(10) || new.files);
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_handoff_au` AFTER UPDATE ON `project_notes` BEGIN
	DELETE FROM project_search WHERE ref = old.id AND kind = 'handoff';
	INSERT INTO project_search(project, kind, ref, state, title, body) VALUES (new.project_id, 'handoff', new.id, new.kind, substr(trim(ltrim(substr(new.summary, 1, instr(new.summary || char(10), char(10)) - 1), '#>*- ')), 1, 200), new.summary || char(10) || new.done || char(10) || new.next || char(10) || new.files);
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_handoff_ad` AFTER DELETE ON `project_notes` BEGIN
	DELETE FROM project_search WHERE ref = old.id AND kind = 'handoff';
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_todo_ai` AFTER INSERT ON `project_todos` BEGIN
	DELETE FROM project_search WHERE ref = new.id AND kind = 'todo';
	INSERT INTO project_search(project, kind, ref, state, title, body) VALUES (new.project_id, 'todo', new.id, new.status, new.title, '');
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_todo_au` AFTER UPDATE OF `title`, `status` ON `project_todos` BEGIN
	DELETE FROM project_search WHERE ref = old.id AND kind = 'todo';
	INSERT INTO project_search(project, kind, ref, state, title, body) VALUES (new.project_id, 'todo', new.id, new.status, new.title, '');
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_todo_ad` AFTER DELETE ON `project_todos` BEGIN
	DELETE FROM project_search WHERE ref = old.id AND kind = 'todo';
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_summary_ai` AFTER INSERT ON `projects` BEGIN
	DELETE FROM project_search WHERE ref = new.id AND kind = 'summary';
	INSERT INTO project_search(project, kind, ref, state, title, body) VALUES (new.id, 'summary', new.id, 'active', new.name, new.summary);
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_summary_au` AFTER UPDATE OF `summary`, `name` ON `projects` BEGIN
	DELETE FROM project_search WHERE ref = old.id AND kind = 'summary';
	INSERT INTO project_search(project, kind, ref, state, title, body) VALUES (new.id, 'summary', new.id, 'active', new.name, new.summary);
END;
--> statement-breakpoint
CREATE TRIGGER `project_search_summary_ad` AFTER DELETE ON `projects` BEGIN
	DELETE FROM project_search WHERE project = old.id;
END;
--> statement-breakpoint
INSERT INTO project_search(project, kind, ref, state, title, body) SELECT project, kind, id, status, title, content FROM brain_memory;
--> statement-breakpoint
INSERT INTO project_search(project, kind, ref, state, title, body) SELECT project_id, 'handoff', id, kind, substr(trim(ltrim(substr(summary, 1, instr(summary || char(10), char(10)) - 1), '#>*- ')), 1, 200), project_notes.summary || char(10) || project_notes.done || char(10) || project_notes.next || char(10) || project_notes.files FROM project_notes;
--> statement-breakpoint
INSERT INTO project_search(project, kind, ref, state, title, body) SELECT project_id, 'todo', id, status, title, '' FROM project_todos;
--> statement-breakpoint
INSERT INTO project_search(project, kind, ref, state, title, body) SELECT id, 'summary', id, 'active', name, summary FROM projects;
