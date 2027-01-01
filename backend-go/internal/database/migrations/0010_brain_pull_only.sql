ALTER TABLE `brain_links` ADD `pull_only` integer DEFAULT 0 NOT NULL;
--> statement-breakpoint
ALTER TABLE `brain_peers` ADD `pull_only` integer DEFAULT 0 NOT NULL;
