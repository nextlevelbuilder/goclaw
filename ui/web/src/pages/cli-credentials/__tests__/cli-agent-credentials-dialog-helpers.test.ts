import { describe, expect, it } from "vitest";
import { buildAgentCredentialPayload } from "../cli-agent-credentials-dialog-helpers";

describe("agent credential payload builder", () => {
  it("builds a PAT payload for git agent credentials", () => {
    const result = buildAgentCredentialPayload({
      isGit: true,
      type: "pat",
      hostScope: " github.com ",
      token: "ghp_test",
      privateKey: "",
      hasExistingSecret: false,
      envEntries: [],
      isNewEntry: true,
    });

    expect(result).toEqual({
      kind: "typed",
      payload: {
        credential_type: "pat",
        host_scope: "github.com",
        blob: { token: "ghp_test" },
      },
    });
  });

  it("keeps an existing typed secret when edit form has no replacement secret", () => {
    const result = buildAgentCredentialPayload({
      isGit: true,
      type: "ssh_key",
      hostScope: "git.example.com:2222",
      token: "",
      privateKey: "",
      hasExistingSecret: true,
      envEntries: [],
      isNewEntry: false,
    });

    expect(result).toEqual({ kind: "no_change" });
  });

  it("requires env vars for a new env credential", () => {
    const result = buildAgentCredentialPayload({
      isGit: false,
      type: "env",
      hostScope: "",
      token: "",
      privateKey: "",
      hasExistingSecret: false,
      envEntries: [],
      isNewEntry: true,
    });

    expect(result).toEqual({ kind: "error", errorKey: "env_required" });
  });

  it("builds a GitHub App payload for git/gh agent credentials", () => {
    const result = buildAgentCredentialPayload({
      isGit: true,
      type: "github_app",
      hostScope: " github.com ",
      token: "",
      privateKey: "-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----\n",
      appId: " 123456 ",
      installationId: " 789012 ",
      hasExistingSecret: false,
      envEntries: [],
      isNewEntry: true,
    });

    expect(result).toEqual({
      kind: "typed",
      payload: {
        credential_type: "github_app",
        host_scope: "github.com",
        blob: {
          app_id: "123456",
          installation_id: "789012",
          private_key: "-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----\n",
        },
      },
    });
  });

  it("keeps an existing GitHub App secret when edit form fields and scope are unchanged", () => {
    const result = buildAgentCredentialPayload({
      isGit: true,
      type: "github_app",
      hostScope: "github.com",
      token: "",
      privateKey: "",
      appId: "",
      installationId: "",
      hasExistingSecret: true,
      initialType: "github_app",
      initialHostScope: "github.com",
      envEntries: [],
      isNewEntry: false,
    });

    expect(result).toEqual({ kind: "no_change" });
  });

  it("rejects changing only host_scope on an existing GitHub App credential without re-entering fields", () => {
    const result = buildAgentCredentialPayload({
      isGit: true,
      type: "github_app",
      hostScope: "github.corp.example",
      token: "",
      privateKey: "",
      appId: "",
      installationId: "",
      hasExistingSecret: true,
      initialType: "github_app",
      initialHostScope: "github.com",
      envEntries: [],
      isNewEntry: false,
    });

    expect(result).toEqual({ kind: "error", errorKey: "git.cred_blob_missing_app_id" });
  });

  it("requires installation_id for a new GitHub App credential", () => {
    const result = buildAgentCredentialPayload({
      isGit: true,
      type: "github_app",
      hostScope: "github.com",
      token: "",
      privateKey: "-----BEGIN RSA PRIVATE KEY-----\nabc\n-----END RSA PRIVATE KEY-----\n",
      appId: "123456",
      installationId: "",
      hasExistingSecret: false,
      envEntries: [],
      isNewEntry: true,
    });

    expect(result).toEqual({ kind: "error", errorKey: "git.cred_blob_missing_installation_id" });
  });
});
