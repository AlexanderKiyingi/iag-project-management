package router

import (
	"github.com/alvor-technologies/iag-platform-go/settings"

	"github.com/iag/project-management/backend/internal/config"
	"github.com/iag/project-management/backend/internal/jobs"
)

// hiddenSettings are variables this service reads that IAG Admin does not
// list: secrets it must never show and platform plumbing (ports, audiences,
// topics, migrations, database tuning) nobody should change from a settings page.
// settings_test.go fails when the code reads a variable that is in neither list.
var hiddenSettings = []string{
	"APP_ENV", "OTEL_SERVICE_NAME", "PORT", "HTTP_PORT", "ADDR", "LOG_LEVEL", "LOG_FORMAT",
	"DATABASE_URL", "AUTO_MIGRATE", "REDIS_URL",
	"DB_POOLER_MODE", "DB_MAX_CONNS", "DB_MIN_CONNS", "DB_MAX_CONN_LIFETIME", "DB_MAX_CONN_IDLE_TIME",
	"DB_CONNECT_TIMEOUT", "DB_QUERY_EXEC_MODE",
	"JWT_ISSUER", "JWKS_URL", "AUDIENCE", "AUTH_TOKEN_URL", "GATEWAY_API_PREFIX",
	"SERVICE_CLIENT_ID", "SERVICE_CLIENT_SECRET",
	"CONSUMER_GROUP_ID", "CONSUMER_DLQ_TOPIC",
}

// SettingsRegistry describes Project Manager's settings for IAG Admin
// (GET /api/v1/admin/settings).
func SettingsRegistry(c config.Config) *settings.Registry {
	archive := jobs.DefaultArchiveConfig()
	daysOf := func(d interface{ Hours() float64 }) int { return int(d.Hours() / 24) }
	return settings.New("iag-project-management",
		// Reminders
		settings.Setting{
			Key: "REMINDERS_INTERVAL", Group: "Reminders", Kind: settings.Duration, Default: "15m",
			Label:       "Check for due reminders every",
			Description: "How often message and task-due reminders are looked for and sent.",
			Current:     func() any { return c.RemindersInterval },
		},
		settings.Setting{
			Key: "TASK_DUE_REMINDER_DAYS", Group: "Reminders", Kind: settings.Int, Default: "7",
			Label:       "Remind about tasks due within (days)",
			Description: "Tasks due within this many days are reminded. 0 reminds only on the due day.",
			Current:     func() any { return jobs.TaskDueReminderDays() },
		},
		settings.Setting{
			Key: "NOTIFY_CHANNEL", Group: "Reminders", Kind: settings.Text, Default: "email",
			Label:   "Send reminders by",
			Current: func() any { return jobs.NotifyChannel() },
		},
		settings.Setting{
			Key: "NOTIFY_DEFAULT_RECIPIENT", Group: "Reminders", Kind: settings.Text,
			Label:       "Send reminders to",
			Description: "The address used when a reminder has no one specific to address. Unset: those reminders are not sent.",
			Current:     func() any { return jobs.NotifyDefaultRecipient() },
		},

		// Clean-up
		settings.Setting{
			Key: "ARCHIVE_INTERVAL", Group: "Clean-up", Kind: settings.Duration, Default: "24h",
			Label:       "Clean up old records every",
			Description: "How often old audit entries, notifications and inactive chats are trimmed.",
			Current:     func() any { return c.ArchiveInterval },
		},
		settings.Setting{
			Key: "AUDIT_RETENTION_DAYS", Group: "Clean-up", Kind: settings.Int, Default: "90",
			Label:       "Keep audit entries for (days)",
			Description: "Older entries are removed in each clean-up. 0 keeps them for ever.",
			Current:     func() any { return daysOf(archive.AuditRetention) },
		},
		settings.Setting{
			Key: "NOTIFICATION_RETENTION_DAYS", Group: "Clean-up", Kind: settings.Int, Default: "30",
			Label:       "Keep notifications for (days)",
			Description: "Older notifications are removed in each clean-up. 0 keeps them for ever.",
			Current:     func() any { return daysOf(archive.NotificationRetention) },
		},
		settings.Setting{
			Key: "INACTIVE_CHAT_DAYS", Group: "Clean-up", Kind: settings.Int, Default: "180",
			Label:       "Trim chats quiet for (days)",
			Description: "Messages in chats with no activity for this long are removed. 0 keeps them for ever.",
			Current:     func() any { return daysOf(archive.InactiveChatThreshold) },
		},

		// Events
		settings.Setting{
			Key: "EVENT_BUS_ENABLED", Group: "Events", Kind: settings.Bool, Default: "false",
			Label:       "Publish events",
			Description: "Announce project and task changes on the event bus for other tools to follow. Off: other tools are not told.",
			Current:     func() any { return c.EventBusEnabled },
		},
		settings.Setting{
			Key: "CONSUMER_ENABLED", Group: "Events", Kind: settings.Bool, Default: "false",
			Label:       "Follow commercial events",
			Description: "Listen to the commercial event stream (for example won deals). Off: those events are ignored.",
			ConnectsTo:  "crm",
			Current:     func() any { return c.ConsumerEnabled },
		},

		// Files and limits
		settings.Setting{
			Key: "PM_UPLOAD_DIR", Group: "Files and limits", Kind: settings.Text, Default: "./data/pm-uploads",
			Label:       "Upload folder",
			Description: "Where uploaded files are kept. A local folder is lost on redeploy unless a volume is attached.",
			Current:     func() any { return c.UploadDir },
		},
		settings.Setting{
			Key: "REQUEST_TIMEOUT", Group: "Files and limits", Kind: settings.Duration, Default: "30s",
			Label:   "Longest time a request may take",
			Current: func() any { return getRequestTimeout() },
		},

		// Connections
		settings.Setting{Key: "FINANCE_API_URL", Group: "Connections", Kind: settings.Address, ConnectsTo: "finance",
			Label: "Finance address", Description: "Unset: derived from this service's public address.",
			Current: func() any { return c.FinanceAPIURL }},
		settings.Setting{Key: "USERS_API_URL", Group: "Connections", Kind: settings.Address, ConnectsTo: "platform",
			Label: "Users address", Description: "Unset: derived from this service's public address.",
			Current: func() any { return c.UsersAPIURL }},
		settings.Setting{Key: "CHAT_API_URL", Group: "Connections", Kind: settings.Address, ConnectsTo: "platform",
			Label: "Chat address", Description: "Unset: project chat threads are off.",
			Current: func() any { return c.ChatAPIURL }},
		settings.Setting{Key: "SHARE_CHECK_URL", Group: "Connections", Kind: settings.Address, ConnectsTo: "platform",
			Label: "Share-link check address", Description: "Sign-in service endpoint that checks shared links. Unset: worked out from the sign-in key address.",
			Current: func() any { return c.ShareCheckURL }},
		settings.Setting{Key: "KAFKA_BROKERS", Group: "Connections", Kind: settings.Address,
			Label: "Event bus", Current: func() any { return c.KafkaBrokers }},
		settings.Setting{Key: "PUBLIC_API_URL", Group: "Connections", Kind: settings.Address,
			Label: "This service's public address", Current: func() any { return c.PublicAPIURL }},
		settings.Setting{Key: "CORS_ALLOWED_ORIGINS", Group: "Connections", Kind: settings.List,
			Label:       "Web apps allowed to call Project Manager",
			Description: "Older names CORS_ALLOW_ORIGIN, CORS_ORIGIN, ALLOWED_ORIGINS and CORS_ORIGINS are read too.",
			Current:     func() any { return c.CORSOrigin }},
	)
}
