import { formatUserLabel } from "@/lib/format-user-label";

type ContactLike = {
  display_name?: string;
  username?: string;
  tenant_user_id?: string;
} | null;
type Resolver = (id: string) => ContactLike;

export interface SenderDescription {
  /** What to show first: user ID, then the channel name, then the formatted ID. */
  primary: string;
  /** Extra detail, always ending in the raw sender ID; null when primary already shows it. */
  secondary: string | null;
}

/**
 * Describe a pairing sender for admins who must find a user again.
 *
 * Order for primary: the user ID (tenant user the contact is merged into,
 * else the user ID typed on the login page for a browser pairing), then the
 * name from the channel (contact, else pairing metadata), then the ID.
 * Pairing metadata covers senders who are not paired yet: they have no
 * contact row because contacts are only collected for processed messages.
 */
export function describeSender(
  senderId: string,
  resolve?: Resolver,
  metadata?: Record<string, string> | null,
  /** Label for a group known only by who asked to pair it (no group name from the channel). */
  groupRequestedBy?: (name: string) => string,
): SenderDescription {
  const contact = resolve?.(senderId) ?? null;
  const name = contact?.display_name || metadata?.display_name || metadata?.chat_title;
  const username = contact?.username || metadata?.username;
  const channelName = [name, username && `@${username}`].filter(Boolean).join(" · ");

  const userId = contact?.tenant_user_id || metadata?.user_id;
  if (userId) {
    return {
      primary: userId,
      secondary: [channelName, senderId].filter(Boolean).join(" · "),
    };
  }
  if (channelName) {
    return { primary: channelName, secondary: senderId };
  }
  if (metadata?.requested_by && groupRequestedBy) {
    return { primary: groupRequestedBy(metadata.requested_by), secondary: senderId };
  }
  return { primary: formatUserLabel(senderId), secondary: null };
}

/** One-line form for confirm dialogs: "Name (id)" or just the ID. */
export function senderText(senderId: string, d: SenderDescription): string {
  return d.secondary ? `${d.primary} (${senderId})` : senderId;
}
