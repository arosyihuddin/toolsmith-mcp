CREATE TABLE `browser_credentials` (
	`id` text PRIMARY KEY NOT NULL,
	`name` text NOT NULL,
	`label` text,
	`username_secret` text,
	`password_secret` text NOT NULL,
	`domains` text NOT NULL,
	`hide_username` integer DEFAULT false NOT NULL,
	`last_used_at` text,
	`created_at` text NOT NULL,
	`updated_at` text NOT NULL
);
--> statement-breakpoint
CREATE INDEX `idx_browser_credentials_name` ON `browser_credentials` (`name`);