CREATE TABLE IF NOT EXISTS `toolsmith_admin_sessions` (
  `token_hash` text PRIMARY KEY NOT NULL,
  `expires_at` integer NOT NULL
);
--> statement-breakpoint
CREATE TABLE IF NOT EXISTS `terminal_sessions` (
  `id` text PRIMARY KEY NOT NULL,
  `owner_id` text NOT NULL,
  `title` text NOT NULL,
  `cwd` text NOT NULL,
  `scope` text NOT NULL,
  `workspace_root` text,
  `status` text NOT NULL,
  `created_at` text NOT NULL,
  `updated_at` text NOT NULL,
  `exit_code` integer,
  `output` text NOT NULL DEFAULT ''
);
--> statement-breakpoint
CREATE INDEX IF NOT EXISTS `idx_terminal_sessions_owner_created` ON `terminal_sessions` (`owner_id`,`created_at`);
