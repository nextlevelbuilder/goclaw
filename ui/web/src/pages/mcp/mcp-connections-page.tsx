import { useEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";
import { useQuery, useQueryClient } from "@tanstack/react-query";
import { Plug, Loader2, ExternalLink } from "lucide-react";
import { Button } from "@/components/ui/button";
import { Badge } from "@/components/ui/badge";
import { PageHeader } from "@/components/shared/page-header";
import { EmptyState } from "@/components/shared/empty-state";
import { TableSkeleton } from "@/components/shared/loading-skeleton";
import { useHttp } from "@/hooks/use-ws";
import { useWsEvent } from "@/hooks/use-ws-event";
import { queryKeys } from "@/lib/query-keys";
import { useAuthStore } from "@/stores/use-auth-store";
import { toast } from "@/stores/use-toast-store";
import type { MCPOAuthConnection } from "@/types/mcp";

/** Where users without admin rights sign in to per-user OAuth MCP servers. */
export function MCPConnectionsPage() {
  const { t } = useTranslation("mcp");
  const http = useHttp();
  const queryClient = useQueryClient();
  const userId = useAuthStore((s) => s.userId);
  const [pendingId, setPendingId] = useState<string | null>(null);
  const popupRef = useRef<Window | null>(null);

  const { data: connections = [], isLoading, isError } = useQuery({
    queryKey: queryKeys.mcp.connections,
    queryFn: async () => {
      const res = await http.get<{ connections: MCPOAuthConnection[] }>("/v1/mcp/oauth/connections");
      return res.connections ?? [];
    },
  });

  const finish = () => {
    popupRef.current?.close();
    popupRef.current = null;
    setPendingId(null);
    queryClient.invalidateQueries({ queryKey: queryKeys.mcp.connections });
  };

  useWsEvent("mcp.oauth_complete", (payload: unknown) => {
    const p = payload as { serverId?: string; userId?: string; status?: string; error?: string };
    if (p.serverId !== pendingId || p.userId !== userId) return;
    if (p.status !== "success") toast.error(t("connections.connectFailed"), p.error ?? "");
    finish();
  });

  // The user may close the sign-in window without finishing.
  useEffect(() => {
    if (!pendingId) return;
    const timer = window.setInterval(() => {
      if (popupRef.current?.closed) finish();
    }, 1000);
    return () => window.clearInterval(timer);
  });

  useEffect(() => () => popupRef.current?.close(), []);

  const connect = async (serverId: string) => {
    // Open before the request: browsers block pop-ups opened after an await.
    const popup = window.open("", "mcp-oauth", "width=600,height=700,menubar=no,toolbar=no");
    if (!popup) {
      toast.error(t("connections.connectFailed"), t("connections.popupBlocked"));
      return;
    }
    popupRef.current = popup;
    setPendingId(serverId);
    try {
      const { auth_url, completed } = await http.post<{ auth_url: string; completed?: boolean }>(
        "/v1/mcp/oauth/start",
        { server_id: serverId, user_id: userId },
      );
      // client_credentials completes server-side with no browser redirect.
      if (completed || !auth_url) finish();
      else popup.location.href = auth_url;
    } catch (err) {
      toast.error(t("connections.connectFailed"), err instanceof Error ? err.message : "");
      finish();
    }
  };

  const disconnect = async (serverId: string) => {
    setPendingId(serverId);
    try {
      await http.delete(`/v1/mcp/oauth/token/${serverId}?user_id=${encodeURIComponent(userId)}`);
    } catch (err) {
      toast.error(t("connections.disconnectFailed"), err instanceof Error ? err.message : "");
    } finally {
      finish();
    }
  };

  return (
    <div className="p-4 sm:p-6 pb-10">
      <PageHeader title={t("connections.title")} description={t("connections.description")} />

      <div className="mt-4">
        {isLoading ? (
          <TableSkeleton rows={3} />
        ) : isError ? (
          <p className="text-sm text-destructive">{t("connections.loadFailed")}</p>
        ) : connections.length === 0 ? (
          <EmptyState icon={Plug} title={t("connections.emptyTitle")} description={t("connections.emptyDescription")} />
        ) : (
          <ul className="divide-y rounded-md border">
            {connections.map((c) => {
              const pending = pendingId === c.server_id;
              return (
                <li key={c.server_id} className="flex flex-col gap-3 px-4 py-3 sm:flex-row sm:items-center sm:justify-between">
                  <div className="flex min-w-0 items-center gap-2">
                    <Plug className="h-4 w-4 shrink-0 text-muted-foreground" />
                    <span className="truncate font-medium">{c.display_name || c.name}</span>
                    <Badge variant={c.connected ? "default" : "secondary"}>
                      {t(c.connected ? "connections.connected" : c.expired ? "connections.expired" : "connections.notConnected")}
                    </Badge>
                  </div>
                  {c.connected ? (
                    <Button variant="outline" size="sm" disabled={pendingId !== null} onClick={() => disconnect(c.server_id)}>
                      {pending && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
                      {t("connections.disconnect")}
                    </Button>
                  ) : (
                    <Button size="sm" className="gap-1" disabled={pendingId !== null} onClick={() => connect(c.server_id)}>
                      {pending ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <ExternalLink className="h-3.5 w-3.5" />}
                      {pending ? t("connections.waiting") : t(c.expired ? "connections.reconnect" : "connections.connect")}
                    </Button>
                  )}
                </li>
              );
            })}
          </ul>
        )}
      </div>
    </div>
  );
}
