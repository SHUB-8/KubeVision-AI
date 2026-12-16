import { useEffect } from 'react';

/**
 * Updates `document.title` when navigating between views or inspecting a trace
 * so screen readers and browser history reflect the active context.
 */
export function useDocumentTitle(viewLabel: string, detail?: string | null) {
  useEffect(() => {
    const parts = [detail ? `${viewLabel}: ${detail}` : viewLabel, 'KubeVision AI'];
    document.title = parts.filter(Boolean).join(' — ');
  }, [viewLabel, detail]);
}
