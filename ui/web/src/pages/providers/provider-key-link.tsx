import { ExternalLink } from "lucide-react";
import { useTranslation } from "react-i18next";
import { PROVIDER_TYPES } from "@/constants/providers";

export function ProviderKeyLink({ providerType }: { providerType: string }) {
  const { t } = useTranslation("providers");
  const url = PROVIDER_TYPES.find((p) => p.value === providerType)?.apiKeyUrl;
  if (!url) return null;

  return (
    <a
      href={url}
      target="_blank"
      rel="noopener noreferrer"
      className="inline-flex items-center gap-1 text-xs font-medium text-primary hover:underline"
    >
      {t("apiKey.get")}
      <ExternalLink className="size-3" aria-hidden="true" />
    </a>
  );
}
