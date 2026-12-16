import React, { useEffect, useRef, useState } from 'react';
import { useApp } from '../../context/useApp';
import type { ToastMessage } from '../../context/useApp';
import { CheckCircle, XCircle, AlertTriangle, Info, X } from 'lucide-react';
import { IconButton } from '../common/IconButton';

const NON_ERROR_TOAST_MS = 6000;

interface ToastItemProps {
  toast: ToastMessage;
  persistToasts: boolean;
  onDismiss: (id: string) => void;
}

const ToastItem: React.FC<ToastItemProps> = ({ toast, persistToasts, onDismiss }) => {
  const [paused, setPaused] = useState(false);
  const remainingRef = useRef(NON_ERROR_TOAST_MS);
  const startedAtRef = useRef(0);

  const autoDismiss = toast.type !== 'error' && !persistToasts;

  useEffect(() => {
    if (!autoDismiss || paused) return;
    startedAtRef.current = Date.now();
    const timer = window.setTimeout(() => {
      onDismiss(toast.id);
    }, Math.max(0, remainingRef.current));
    return () => {
      window.clearTimeout(timer);
      const elapsed = Date.now() - startedAtRef.current;
      remainingRef.current = Math.max(0, remainingRef.current - elapsed);
    };
  }, [autoDismiss, paused, toast.id, onDismiss]);

  return (
    <div
      onMouseEnter={() => setPaused(true)}
      onMouseLeave={() => setPaused(false)}
      onFocus={() => setPaused(true)}
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget as Node | null)) {
          setPaused(false);
        }
      }}
      className={`pointer-events-auto flex items-start gap-2.5 p-3 rounded-md border text-xs font-mono shadow-lg ${
        toast.type === 'success'
          ? 'bg-slate-900 border-emerald-500/40 text-emerald-300'
          : toast.type === 'error'
            ? 'bg-slate-900 border-rose-500/40 text-rose-300'
            : toast.type === 'warning'
              ? 'bg-slate-900 border-amber-500/40 text-amber-300'
              : 'bg-slate-900 border-cyan-500/40 text-cyan-300'
      }`}
    >
      {toast.type === 'success' && <CheckCircle className="w-4 h-4 shrink-0 mt-0.5" aria-hidden="true" />}
      {toast.type === 'error' && <XCircle className="w-4 h-4 shrink-0 mt-0.5" aria-hidden="true" />}
      {toast.type === 'warning' && <AlertTriangle className="w-4 h-4 shrink-0 mt-0.5" aria-hidden="true" />}
      {toast.type === 'info' && <Info className="w-4 h-4 shrink-0 mt-0.5" aria-hidden="true" />}
      <span className="flex-1 text-slate-200 leading-relaxed break-words">{toast.message}</span>
      <IconButton
        label="Dismiss notification"
        onClick={() => onDismiss(toast.id)}
        className="text-slate-400 hover:text-white shrink-0"
      >
        <X className="w-3.5 h-3.5" aria-hidden="true" />
      </IconButton>
    </div>
  );
};

export const ToastContainer: React.FC = () => {
  const { toasts, removeToast, persistToasts } = useApp();
  const politeToasts = toasts.filter((t) => t.type !== 'error');
  const errorToasts = toasts.filter((t) => t.type === 'error');

  return (
    <div
      data-kv-toast-region=""
      className="fixed bottom-5 inset-x-3 sm:left-auto sm:right-5 sm:max-w-md sm:w-full z-50 flex flex-col gap-2 pointer-events-none"
    >
      <div role="status" aria-live="polite" className="flex flex-col gap-2">
        {politeToasts.map((toast) => (
          <ToastItem
            key={toast.id}
            toast={toast}
            persistToasts={persistToasts}
            onDismiss={removeToast}
          />
        ))}
      </div>
      <div role="alert" aria-live="assertive" className="flex flex-col gap-2">
        {errorToasts.map((toast) => (
          <ToastItem
            key={toast.id}
            toast={toast}
            persistToasts={persistToasts}
            onDismiss={removeToast}
          />
        ))}
      </div>
    </div>
  );
};
