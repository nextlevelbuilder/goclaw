package store

import (
	"context"
	"time"

	"github.com/google/uuid"
)

// ChannelContact represents a user discovered through channel interactions.
// Global (not per-agent): same person on the same platform = one row.
type ChannelContact struct {
	ID              uuid.UUID  `json:"id" db:"id"`
	ChannelType     string     `json:"channel_type" db:"channel_type"`
	ChannelInstance *string    `json:"channel_instance,omitempty" db:"channel_instance"`
	SenderID        string     `json:"sender_id" db:"sender_id"`
	UserID          *string    `json:"user_id,omitempty" db:"user_id"`
	DisplayName     *string    `json:"display_name,omitempty" db:"display_name"`
	Username        *string    `json:"username,omitempty" db:"username"`
	AvatarURL       *string    `json:"avatar_url,omitempty" db:"avatar_url"`
	PeerKind        *string    `json:"peer_kind,omitempty" db:"peer_kind"`
	ContactType     string     `json:"contact_type" db:"contact_type"` // "user", "group", or "topic"
	ThreadID        *string    `json:"thread_id,omitempty" db:"thread_id"`
	ThreadType      *string    `json:"thread_type,omitempty" db:"thread_type"`
	MergedID        *uuid.UUID `json:"merged_id,omitempty" db:"merged_id"`
	// TenantUserID is the user_id of the tenant user this contact is merged
	// into. Only GetContactsBySenderIDs fills it.
	TenantUserID *string `json:"tenant_user_id,omitempty" db:"-"`
	FirstSeenAt     time.Time  `json:"first_seen_at" db:"first_seen_at"`
	LastSeenAt      time.Time  `json:"last_seen_at" db:"last_seen_at"`
}

// ContactListOpts holds pagination and filter options for listing contacts.
type ContactListOpts struct {
	Search           string     // ILIKE on display_name, username, sender_id
	ChannelType      string     // filter by platform (telegram, discord, etc.)
	ChannelInstance  string     // filter by channel instance name
	PeerKind         string     // "direct" or "group"
	ContactType      string     // "user" or "group"
	SnapshotAt       *time.Time // include only contacts discovered at or before this instant
	OrderByFirstSeen bool       // use immutable discovery order for stable background scans
	Limit            int
	Offset           int
}

// ContactStore manages channel contacts (auto-collected user info).
type ContactStore interface {
	// UpsertContact creates or updates a contact. On conflict (tenant_id, channel_type, sender_id, thread_id),
	// updates display_name, username, user_id, channel_instance, and last_seen_at.
	// Pass empty threadID/threadType for base contacts (DM, group root).
	UpsertContact(ctx context.Context, channelType, channelInstance, senderID, userID, displayName, username, peerKind, contactType, threadID, threadType string) error

	// ListContacts searches contacts with pagination and filters.
	ListContacts(ctx context.Context, opts ContactListOpts) ([]ChannelContact, error)

	// CountContacts returns total matching contacts for the given filters.
	CountContacts(ctx context.Context, opts ContactListOpts) (int, error)

	// GetContactsBySenderIDs returns contacts matching the given sender IDs.
	// Returns a map of sender_id → ChannelContact (first match per sender_id).
	GetContactsBySenderIDs(ctx context.Context, senderIDs []string) (map[string]ChannelContact, error)

	// GetContactByID returns a single contact by primary key. Tenant-scoped via context.
	GetContactByID(ctx context.Context, id uuid.UUID) (*ChannelContact, error)

	// GetSenderIDsByContactIDs returns sender_id strings for the given contact UUIDs in one query.
	GetSenderIDsByContactIDs(ctx context.Context, contactIDs []uuid.UUID) ([]string, error)

	// MergeContacts sets merged_id = tenantUserID on all given contact IDs,
	// linking them to a tenant_users identity. Tenant-scoped via context.
	MergeContacts(ctx context.Context, contactIDs []uuid.UUID, tenantUserID uuid.UUID) error

	// UnmergeContacts sets merged_id = NULL on the given contact IDs.
	// Tenant-scoped via context.
	UnmergeContacts(ctx context.Context, contactIDs []uuid.UUID) error

	// GetContactsByMergedID returns all contacts linked to a given merged_id.
	// Tenant-scoped via context.
	GetContactsByMergedID(ctx context.Context, mergedID uuid.UUID) ([]ChannelContact, error)

	// ResolveTenantUserID looks up a contact by (channelType, senderID) and, if
	// the contact has been merged, returns the linked tenant_user's user_id.
	// Returns ("", nil) when the contact is not found or not merged.
	ResolveTenantUserID(ctx context.Context, channelType, senderID string) (string, error)
}

// ContactMetadataStore is an optional extension for platforms that have
// presentation metadata beyond the stable contact fields. Callers must fall
// back to ContactStore when an implementation does not provide it.
type ContactMetadataStore interface {
	UpsertContactWithMetadata(ctx context.Context, channelType, channelInstance, senderID, userID, displayName, username, peerKind, contactType, threadID, threadType string, metadata map[string]string) error
}
