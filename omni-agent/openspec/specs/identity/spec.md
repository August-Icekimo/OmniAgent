## ADDED Requirements

### Requirement: Unified Cross-Platform Identity
The system must maintain a single source of truth for user identities that spans multiple messaging platforms.

#### Scenario: User Identification by Platform ID
- **WHEN** a message is received from a platform (Telegram, LINE)
- **THEN** the system must look up the platform-specific ID (e.g., `chat_id`) in the corresponding account table (`telegram_accounts`, `line_accounts`)
- **AND** resolve it to a unique `user_id` (UUID) from the `users` table.

#### Scenario: Admin Bootstrapping
- **WHEN** the system starts up and no admin exists in the database
- **THEN** it must create an admin user using the `TELEGRAM_ADMIN_CHAT_ID` environment variable.

### Requirement: Stranger Management
The system must stop unrecognized accounts at the gateway and let the admin identify and onboard them.

#### Scenario: Stranger Interaction
- **WHEN** an account not present in `line_accounts`／`telegram_accounts` sends a message
- **THEN** the gateway must NOT enqueue it (no turn is created for it; other users are unaffected)
- **AND** upsert one `stranger_knocks` row per `(platform, external_id)`, incrementing `message_count`
- **AND** store human-identifiable profile data (display name, username, picture, status message, language)
- **AND** reply a standardized "not recognized, admin notified" message only on the first knock.

#### Scenario: Instant Admin Notification
- **WHEN** a knock is new (or its previous notification failed) and not yet resolved
- **THEN** all admins must receive a Telegram notification with the profile data and buttons
  [新增為家人]／[綁到既有成員]／[忽略]
- **AND** `notified_at` is set only when at least one admin received it.

#### Scenario: One-tap Binding
- **WHEN** the admin taps [新增為家人] or picks an existing member
- **THEN** the account mapping is created, the knock is marked `bound`, and the account receives a welcome message.
- **WHEN** the admin taps [忽略]
- **THEN** the knock is marked `ignored` and the account stays silent thereafter.

#### Scenario: Member Management
- **WHEN** an admin sends `/members`
- **THEN** the system lists members with their bound accounts and allows rename, unlink account,
  toggle admin, and delete member (destructive actions require confirmation; admins cannot delete,
  demote, or unlink the Telegram account they are using)
- **AND** unlinked or deleted accounts re-enter the stranger flow on their next message.

#### Scenario: Daily Stranger Summary
- **WHEN** the daily summary task runs
- **THEN** knocks with `notified_at IS NULL` and no resolution must be summarized and sent to admins via Telegram.

### Requirement: Role-based Tool Access
#### Scenario: Admin-only Tools
- **WHEN** the speaker is not an admin
- **THEN** `terminal`, `wake_on_lan`, `cockpit` must not be offered to the model, and any such call must be refused before execution.

#### Scenario: Speaker Awareness
- **WHEN** a conversation is executed
- **THEN** the system prompt must include the current speaker's name and role.
