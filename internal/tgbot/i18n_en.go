package tgbot

var english = Texts{
	Name: "🇬🇧 English",

	CmdMenu: "Open the main menu", CmdStatus: "Status and traffic", CmdInvite: "Invite a friend", CmdRemind: "Payment reminders",
	CmdHelp: "Help and setup guide", CmdLang: "Choose the language", CmdBroadcast: "Broadcast (to groups or a client)", CmdTraffic: "Traffic of clients",
	CmdExtend: "Extend a client", CmdPending: "Pending payments", CmdCancel: "Cancel the current action",

	BtnMenu: "⬅️ Menu", BtnBack: "⬅️ Back", BtnSub: "🔗 Subscription", BtnGuide: "📱 How to connect", BtnAI: "🤖 AI server",
	BtnInvite: "🎁 Invite a friend", BtnCredit: "💳 Pay later", BtnRemind: "🔔 Reminders", BtnRefresh: "🔄 Refresh", BtnHelp: "❓ Help",
	BtnLang: "🌐 Language", BtnBroadcast: "📢 Broadcast", BtnTraffic: "📊 Client traffic", BtnExtend: "⏳ Extend a client", BtnNodes: "🖥 Node status",
	BtnPending: "💰 Pending payments", BtnCreditYes: "✅ Extend and pay later", BtnRemindOff: "🔕 No reminders", BtnNext: "Next",
	BtnCancel: "Cancel", BtnSend: "Send", BtnEdit: "Edit", BtnPickGroups: "👥 Back to groups", BtnApprove: "✅ Confirm",
	BtnReject: "❌ Reject", BtnRemindDays: "%d d. before", BtnPickUsers: "👤 Choose a client (%d)", BtnPinWait: "Wait",
	BtnPinSwitch: "Switch for now", BtnPinSwitchAfterAll: "Switch for now after all", BtnPinWaitAgain: "Go back to waiting",

	Failed: "Something went wrong. Please try again later.", AdminOnly: "Only admins can use this command.",
	Canceled: "Canceled.", AdminMenu: "Admin menu:", LangPick: "Choose your language:", LangSingle: "Only one language is active in this bot: %s.",
	WelcomeNew: "👋 Welcome! Your free plan is active.", WelcomeBack: "👋 Welcome back!",

	Help: `❓ Help

• How to connect: press “📱 How to connect” for step-by-step instructions and links to the apps.
• If the VPN does not connect or you have lost access: update the subscription in the app (the refresh button next to the profile).
• For any other question, write to the admin or to support.

Commands: /menu (menu), /status (traffic and term), /invite (invite a friend)`,
	HelpBilling: "Payments: /remind (reminders), /credit (extend now and pay later)",
	HelpLang:    "Language: /lang",
	Guide: `📱 How to connect

1. Install an app:
• iPhone and iPad – Happ or v2rayTUN (App Store)
• Android – Happ, v2rayTUN or Hiddify (Google Play)
• Windows – Happ, Hiddify or Clash Verge
• macOS – Happ, Hiddify or Clash Verge

2. Copy the subscription link and add it to the app from the clipboard. Or scan the QR code in the app.

3. Press “Connect” and allow the VPN connection if your phone or computer asks.

Downloads:` + guideLinks,

	StatusActive: "🟢 active", StatusDisabled: "⛔ disabled", StatusExpired: "🔴 expired", StatusLimited: "🟠 traffic used up",
	StatusFree: "🆓 free plan", StatusGrace: "🟡 grace period, payment is due", ExpiryNever: "no end date", ExpiryUntil: "until %s",
	Describe: "Status: %s\nTraffic: %s\nTerm: %s", HomeCard: "👤 %s\nStatus: %s\nTraffic: %s\nTerm: %s",
	TrafficUsedNoLimit: "%s used, unlimited", TrafficLeft: "%s left of %s",
	HomeTrafficNoLimit: "%s, unlimited", HomeTraffic: "%s of %s",
	LinkMissing: "Ask the admin for your subscription link.",
	LinkQR: "This is your personal link, do not share it. Scan the QR code in the app, or tap the link to copy it:\n\n%s\n\n" +
		"No app yet? Open “How to connect” in the menu.",
	LinkText:        "This is your personal link, do not share it. Tap to copy it:\n\n%s\n\nNo app yet? Open “How to connect” in the menu.",
	CreditAsk:       "Extend the subscription now and pay later? This is possible once every 30 days.",
	CreditDone:      "Your subscription was extended. Please pay for it later.",
	CreditNotNeeded: "You do not have to pay, so you need no credit.",
	RemindAsk:       "How many days before the subscription ends should I remind you to pay?", RemindOff: "Payment reminders are off.",
	RemindNotNeeded: "You do not have to pay, so there is nothing to remind you of.",
	RemindFormat:    "Format: /remind <days>, for example /remind 3. Send /remind 0 to turn reminders off.",
	RemindSet:       "I will remind you to pay %d d. before the subscription ends.",
	ReminderDue: "Your subscription is valid until %s. Pay in time to keep your access.\n\n" +
		"/status – state of the subscription, /remind – reminder settings.",

	AIAsk: "Which server should open AI sites (ChatGPT, Claude, Gemini and others)?\n\n" +
		"A fixed server gives you a fixed address, so these sites ask you to log in less often. Other traffic is not affected.",
	AINone: "There are no servers to choose for AI sites right now.", AIAuto: "Automatic", AIOffline: "(unavailable)",
	AIDone: "Done. The change takes effect within a minute.",
	PinQuestion: "Your server for AI sites, %s, is unavailable right now.\n\n" +
		"You can wait until it works again or switch to another server for now. With another server, AI sites " +
		"see another address and may ask you to log in again. Other traffic is not affected.",
	PinWait:   "All right, AI sites will wait until your server works again.",
	PinSwitch: "Done. Within a minute, AI sites will open through another server. They return to yours once it works again.",

	InviteCode: "Invite code for one person, valid until %s. It has to be sent to me like this:\n\n/start %s",
	RefTitle:   "🎁 Referral program", RefBaseLevel: "basic", RefLevel: "Your level: %s", RefFriends: "Friends invited: %d",
	RefBonus: "Bonus per friend: %s", RefShare: "Share of your friends' payments: %d%%", RefSubShare: "+ %d%% of what their referrals earn them (up to %d levels)",
	RefEarned: "Earned in total: %s", RefNext: "Until level “%s”, friends left to invite: %d",

	ExtendAsk:    "Send the name of the client and the number of days, for example: ivan 30\n\n/cancel cancels.",
	ExtendFormat: "Format: /extend <client name> <days>, for example /extend ivan 30",
	ExtendRange:  "The number of days must be between -%d and %d and not zero.", Extended: "%s: %+d d.\n\n%s",
	NodesTitle: "Node status:", NodesNone: "no nodes yet", NodeLoad: " – %d online, CPU %.0f%%, RAM %.0f%%", More: "… and %d more",
	TrafficUnavailable: "The traffic of clients is not available.", TrafficNone: "no clients yet", TrafficUnlimited: "unlimited",
	TrafficTitle:  "📊 Client traffic (total: %s, clients: %d):",
	BroadcastNone: "There are no client groups yet.", BroadcastPick: "Who should get the message? Choose groups or single clients and press “Next”.",
	BroadcastPickUsers: "Choose one or more clients and press “Next”:",
	BroadcastTextOnly:  "Only text can be sent. Write a message or send /cancel.", BroadcastTo: "To: %s",
	BroadcastOver:     "This broadcast is over. Send /broadcast to start a new one.",
	BroadcastCanceled: "Broadcast canceled.", BroadcastNothing: "Choose at least one group or client first.",
	BroadcastWrite:   "Now send me the text of the message or press “Cancel”.",
	BroadcastSending: "Sending. Recipients: %d (%s).", BroadcastDone: "Broadcast finished. Sent: %d, not delivered: %d.",
	PendingTitle: "💰 Waiting for a decision: %d", PendingNone: "Nothing is waiting for a decision.",
	PendingUnavailable: "Confirming payments is not available.", PendingAlready: "This has been handled already.",
	PendingFailed:     "It could not be confirmed. Check the client and the plan in the panel.",
	PendingNewPayment: "💰 A payment is waiting for confirmation", PendingNewRequest: "🆓 Request for the free plan",
	PendingNewDeposit: "🛡 Verification deposit for the free plan", PendingClient: "Client: %s", PendingTelegramID: "Telegram ID: %d",
	PendingAmount: "Amount: %s", PendingNote: "Note: %s", PendingCreated: "Created: %s",
	PendingApproved: "✅ Confirmed: %s", PendingRejected: "❌ Rejected: %s",

	PaymentConfirmed: "✅ Your payment of %s is confirmed. Subscription term: %s.",
	PaymentRejected:  "❌ The admin did not confirm your payment of %s. If this is a mistake, write to them.",
	DepositConfirmed: "✅ Your deposit of %s has arrived and your free plan is active. It counts towards your first payment. Open /menu.",
	DepositRejected:  "❌ The admin did not confirm your deposit of %s. If this is a mistake, write to them.",
	FreePlanApproved: "✅ Your request was approved and your free plan is active. Open /menu.",
	FreePlanDenied:   "❌ The admin rejected your request for the free plan.",

	NoSubscription: "You have no subscription yet. Send /start to get one.",
	InviteInvalid:  "This invite code is not valid. Check it, or send /start without a code.",
	NoFreePlan:     "There is no free plan at the moment. Please contact the admin.",
	NameTaken:      "The name of your account is already taken. Please contact the admin.",
	FreePlanUsed:   "You have already used the free plan. Please contact the admin.",

	AccountDisabled: "Your account is disabled. Please contact the admin.", CreditFreePlan: "Paying later is not available on the free plan.",
	CreditPerpetual: "Your subscription has no end date, so you need no credit.",
	CreditCooldown:  "You can pay later once every 30 days. The next time is %s.",
	ClientUnknown:   "There is no client with this name.",
	AIFixedByAdmin:  "The admin has assigned you a server for all traffic, so there is nothing to choose.",
	AIExitGone:      "This server is no longer available. Choose another one.", PinOver: "Your server is available again, nothing has to change.",
	InviteTooMany: "Unused invite codes: %d. Wait until one of them is used or expires.",
	RemindRange:   "Enter a number of days from 0 to %d.",
	GateDeposit: "To protect the free plan from bots, we ask for a verification deposit of %s. The full amount counts towards your first payment. " +
		"Contact the admin to pay it, then send /start again.",
	GateOrDeposit: "\n\nIf you do not want to wait, you can pay a verification deposit of %s. The full amount counts towards your first payment. " +
		"Contact the admin for this.",
	GateTooMany:   "Too many requests are waiting right now. Please try again later.",
	GateRequested: "Your request for the free plan was sent to the admin. Once it is approved, send /start again.",
	GateRejected:  "The admin rejected your request for the free plan.",
	GateWaiting:   "Your request for the free plan is waiting for the admin. Once it is approved, send /start again.",
}
