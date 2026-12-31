CREATE TABLE `project_skills` (
	`project_id` text NOT NULL,
	`skill_name` text NOT NULL,
	`enabled` integer NOT NULL,
	`updated_at` text NOT NULL,
	PRIMARY KEY(`project_id`, `skill_name`)
);
--> statement-breakpoint
CREATE TABLE `skills` (
	`name` text PRIMARY KEY NOT NULL,
	`description` text DEFAULT '' NOT NULL,
	`source` text DEFAULT 'manual' NOT NULL,
	`has_scripts` integer DEFAULT false NOT NULL,
	`enabled_by_default` integer DEFAULT true NOT NULL,
	`created_at` text NOT NULL,
	`updated_at` text NOT NULL
);
