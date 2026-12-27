CREATE TABLE `brain_events` (
	`seq` integer PRIMARY KEY AUTOINCREMENT NOT NULL,
	`project` text NOT NULL,
	`brain` text NOT NULL,
	`item` text NOT NULL,
	`revision` text NOT NULL,
	`payload` text NOT NULL,
	`pending` integer NOT NULL,
	FOREIGN KEY (`project`) REFERENCES `projects`(`id`) ON UPDATE no action ON DELETE cascade
);
--> statement-breakpoint
CREATE UNIQUE INDEX `brain_revision` ON `brain_events` (`project`,`brain`,`revision`);--> statement-breakpoint
CREATE INDEX `brain_history` ON `brain_events` (`project`,`brain`,`item`,`seq`);--> statement-breakpoint
CREATE INDEX `brain_stream` ON `brain_events` (`project`,`brain`,`pending`,`seq`);--> statement-breakpoint
CREATE TABLE `brain_links` (
	`project` text PRIMARY KEY NOT NULL,
	`brain` text NOT NULL,
	`replica` text NOT NULL,
	`mode` text NOT NULL,
	`categories` text NOT NULL,
	`endpoint` text,
	`credential` text,
	`cursor` integer DEFAULT 0 NOT NULL,
	`checkpoint` text,
	`state` text NOT NULL,
	`synced` text,
	FOREIGN KEY (`project`) REFERENCES `projects`(`id`) ON UPDATE no action ON DELETE cascade
);
--> statement-breakpoint
CREATE TABLE `brain_memory` (
	`project` text NOT NULL,
	`id` text NOT NULL,
	`kind` text NOT NULL,
	`content` text NOT NULL,
	`revision` text NOT NULL,
	`author` text NOT NULL,
	`updated` text NOT NULL,
	PRIMARY KEY(`project`, `id`),
	FOREIGN KEY (`project`) REFERENCES `projects`(`id`) ON UPDATE no action ON DELETE cascade
);
--> statement-breakpoint
CREATE TABLE `brain_peers` (
	`digest` text PRIMARY KEY NOT NULL,
	`project` text NOT NULL,
	`replica` text,
	`expires` integer,
	`revoked` integer DEFAULT 0 NOT NULL,
	FOREIGN KEY (`project`) REFERENCES `brain_links`(`project`) ON UPDATE no action ON DELETE cascade
);
