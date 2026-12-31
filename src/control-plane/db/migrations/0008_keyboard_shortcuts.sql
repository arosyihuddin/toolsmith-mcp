CREATE TABLE `keyboard_shortcuts` (
	`id` text PRIMARY KEY NOT NULL,
	`name` text NOT NULL,
	`keys` text NOT NULL,
	`created_at` text NOT NULL,
	`updated_at` text NOT NULL
);
--> statement-breakpoint
CREATE UNIQUE INDEX `keyboard_shortcuts_name` ON `keyboard_shortcuts` (lower(`name`));
