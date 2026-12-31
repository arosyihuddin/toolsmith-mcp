CREATE TABLE `project_activity` (
	`id` text PRIMARY KEY NOT NULL,
	`project_id` text NOT NULL,
	`session_id` text,
	`agent` text NOT NULL,
	`action` text NOT NULL,
	`detail` text DEFAULT '' NOT NULL,
	`path` text,
	`created_at` text NOT NULL
);
--> statement-breakpoint
CREATE INDEX `idx_project_activity_project` ON `project_activity` (`project_id`,`created_at`);--> statement-breakpoint
CREATE INDEX `idx_project_activity_session` ON `project_activity` (`session_id`);--> statement-breakpoint
CREATE TABLE `project_notes` (
	`id` text PRIMARY KEY NOT NULL,
	`project_id` text NOT NULL,
	`kind` text NOT NULL,
	`agent` text NOT NULL,
	`session_id` text,
	`summary` text NOT NULL,
	`done` text DEFAULT '[]' NOT NULL,
	`next` text DEFAULT '[]' NOT NULL,
	`files` text DEFAULT '[]' NOT NULL,
	`pinned` integer DEFAULT false NOT NULL,
	`created_at` text NOT NULL,
	`updated_at` text NOT NULL
);
--> statement-breakpoint
CREATE INDEX `idx_project_notes_project` ON `project_notes` (`project_id`,`created_at`);--> statement-breakpoint
CREATE TABLE `project_todos` (
	`id` text PRIMARY KEY NOT NULL,
	`project_id` text NOT NULL,
	`title` text NOT NULL,
	`status` text DEFAULT 'pending' NOT NULL,
	`position` integer DEFAULT 0 NOT NULL,
	`updated_by` text,
	`created_at` text NOT NULL,
	`updated_at` text NOT NULL
);
--> statement-breakpoint
CREATE INDEX `idx_project_todos_project` ON `project_todos` (`project_id`,`position`);--> statement-breakpoint
CREATE TABLE `projects` (
	`id` text PRIMARY KEY NOT NULL,
	`name` text NOT NULL,
	`root` text NOT NULL,
	`summary` text DEFAULT '' NOT NULL,
	`summary_updated_by` text,
	`summary_updated_at` text,
	`last_agent` text,
	`last_active_at` text,
	`created_at` text NOT NULL,
	`updated_at` text NOT NULL
);
--> statement-breakpoint
CREATE INDEX `idx_projects_root` ON `projects` (`root`);