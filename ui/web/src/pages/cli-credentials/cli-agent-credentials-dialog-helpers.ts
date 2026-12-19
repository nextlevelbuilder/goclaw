import type { CLIEnvEntryResponse, CLIEnvPayload } from "@/types/cli-credential";
import type { ManualEnvEntry } from "./cli-credential-env-vars-section";
import type { GitCredentialType } from "./cli-credential-git-fields";

export function entriesFromEnv(env: Record<string, CLIEnvEntryResponse> | null | undefined): ManualEnvEntry[] {
  if (!env || Object.keys(env).length === 0) return [];
  return Object.entries(env).map(([key, entry]) => ({
    key,
    value: entry.value ?? "",
    kind: entry.kind ?? "sensitive",
  }));
}

export function envPayloadFromEntries(entries: ManualEnvEntry[]): CLIEnvPayload {
  const env: CLIEnvPayload = {};
  for (const entry of entries) {
    const key = entry.key.trim();
    if (key) env[key] = { kind: entry.kind, value: entry.value };
  }
  return env;
}

export type AgentCredentialPayloadResult =
  | {
      kind: "typed";
      payload: {
        credential_type: "pat" | "ssh_key" | "github_app";
        host_scope: string;
        blob: Record<string, string>;
      };
    }
  | { kind: "env"; payload: { env: CLIEnvPayload } }
  | { kind: "no_change" }
  | { kind: "error"; errorKey: string };

export function buildAgentCredentialPayload(input: {
  isGit: boolean;
  type: GitCredentialType;
  hostScope: string;
  token: string;
  privateKey: string;
  appId?: string;
  installationId?: string;
  hasExistingSecret: boolean;
  initialType?: GitCredentialType;
  initialHostScope?: string;
  envEntries: ManualEnvEntry[];
  isNewEntry: boolean;
}): AgentCredentialPayloadResult {
  const {
    isGit,
    type,
    hostScope,
    token,
    privateKey,
    appId = "",
    installationId = "",
    hasExistingSecret,
    initialType,
    initialHostScope,
    envEntries,
    isNewEntry,
  } = input;
  if (isGit && type !== "env") {
    const scope = hostScope.trim();
    if (!scope) return { kind: "error", errorKey: "git.cred_host_scope_required" };
    // Only treat blank secret fields as a no-op when neither type nor host_scope
    // changed; otherwise require the secret fields so scope/type edits are never
    // silently discarded.
    const scopeUnchanged =
      initialHostScope === undefined || scope.toLowerCase() === initialHostScope.trim().toLowerCase();
    const typeUnchanged = initialType === undefined || type === initialType;
    const canKeepExistingSecret = hasExistingSecret && scopeUnchanged && typeUnchanged;

    if (type === "pat") {
      if (!token) return canKeepExistingSecret ? { kind: "no_change" } : { kind: "error", errorKey: "git.cred_blob_missing_token" };
      return { kind: "typed", payload: { credential_type: "pat", host_scope: scope, blob: { token } } };
    }
    if (type === "github_app") {
      const trimmedAppId = appId.trim();
      const trimmedInstallationId = installationId.trim();
      const trimmedKey = privateKey.trim();
      if (!trimmedAppId && !trimmedInstallationId && !trimmedKey && canKeepExistingSecret) {
        return { kind: "no_change" };
      }
      if (!trimmedAppId) return { kind: "error", errorKey: "git.cred_blob_missing_app_id" };
      if (!trimmedInstallationId) return { kind: "error", errorKey: "git.cred_blob_missing_installation_id" };
      if (!trimmedKey) return { kind: "error", errorKey: "git.cred_blob_missing_private_key" };
      return {
        kind: "typed",
        payload: {
          credential_type: "github_app",
          host_scope: scope,
          blob: {
            app_id: trimmedAppId,
            installation_id: trimmedInstallationId,
            private_key: privateKey,
          },
        },
      };
    }
    if (!privateKey.trim()) return canKeepExistingSecret ? { kind: "no_change" } : { kind: "error", errorKey: "git.cred_blob_missing_key" };
    return { kind: "typed", payload: { credential_type: "ssh_key", host_scope: scope, blob: { key: privateKey } } };
  }
  const env = envPayloadFromEntries(envEntries);
  if (isNewEntry && Object.keys(env).length === 0) return { kind: "error", errorKey: "env_required" };
  return { kind: "env", payload: { env } };
}
