import { useTranslation } from 'react-i18next'
import { BrowserOpenURL } from '../../../wailsjs/runtime/runtime'

export function ProviderKeyLink({ url }: { url?: string }) {
  const { t } = useTranslation('providers')
  if (!url) return null

  return (
    <button
      type="button"
      className="text-xs text-accent hover:underline cursor-pointer"
      onClick={() => BrowserOpenURL(url)}
    >
      {t('apiKey.get')}
    </button>
  )
}
