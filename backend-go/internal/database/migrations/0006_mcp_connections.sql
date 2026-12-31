CREATE TABLE `mcp_connections` (
	`id` text PRIMARY KEY NOT NULL,
	`transport` text NOT NULL,
	`client_name` text,
	`client_version` text,
	`protocol_version` text,
	`user_agent` text,
	`origin` text,
	`remote_address` text,
	`auth` text NOT NULL,
	`oauth_client_id` text,
	`connected_at` text NOT NULL,
	`last_activity_at` text NOT NULL,
	`disconnected_at` text,
	`close_reason` text
);
--> statement-breakpoint
CREATE INDEX `idx_mcp_connections_connected` ON `mcp_connections` (`connected_at`);