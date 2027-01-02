// Package tgbot is the built-in Telegram bot, through which users get a free plan, check
// their subscription and take credit, and admins extend users and send messages to groups.
//
// Data flow: Bot.Run asks the Telegram Bot API for new messages (long polling, so the
// panel needs no public URL), turns each command into one call of the Backend and sends
// the answer. The Backend is the internal API of the panel, so the bot is bound to the
// same rules, audit log and webhooks as the REST API.
//
// menu.go is the home screen: a summary of the account with the same functions as buttons, and the
// choice of a server for AI services. qr.go draws the subscription link as a QR code.
//
// The bot also writes on its own: reminders of payments (remind.go), alerts and questions
// about a failed pinned server (prompt.go), and broadcasts (broadcast.go). The buttons under
// its messages come back as callback queries, which Telegram authenticates like messages.
//
// approvals.go asks admins about pending payments and requests for the free plan.
//
// i18n.go holds all texts, including the refusals (UserError) of the Backend. The admin chooses the
// languages; if there are several, each user picks one.
//
// Boundaries: the bot keeps no accounts and has no access to the store. It trusts the
// sender ID, which Telegram sets and users cannot forge, and it answers in private chats
// only, because answers contain subscription links. See
// spec/features/billing-and-integrations.md.
package tgbot
