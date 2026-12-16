import React, { useState, useEffect, useRef } from 'react';
import { useApp } from '../../context/useApp';
import { api } from '../../services/api';
import { UISettings, ThresholdSettings, DisplaySettings } from '../../types/api';
import { LoadingSpinner } from '../common/LoadingSpinner';
import { Tabs, TabPanel } from '../common/Tabs';
import {
  Save,
  Activity,
  Layers,
  Loader2,
} from 'lucide-react';

type ThresholdTone = 'warn' | 'crit';

/**
 * Dirty check against the persisted config, compared field by field: key order
 * and object identity must not decide whether an unchanged form looks unsaved.
 */
const isConfigDirty = (saved: UISettings, draft: UISettings): boolean =>
  saved.theme !== draft.theme ||
  saved.refreshInterval !== draft.refreshInterval ||
  saved.timeWindow !== draft.timeWindow ||
  saved.namespace !== draft.namespace ||
  (Object.keys(saved.thresholds) as (keyof ThresholdSettings)[]).some(
    (key) => saved.thresholds[key] !== draft.thresholds[key]
  ) ||
  (Object.keys(saved.display) as (keyof DisplaySettings)[]).some(
    (key) => saved.display[key] !== draft.display[key]
  );

interface ThresholdControlProps {
  id: string;
  label: string;
  /** Stored value: a request fraction for rates, seconds for latency. */
  value: number;
  min: number;
  max: number;
  step: number;
  tone: ThresholdTone;
  /** Human-readable read-out of the current value, e.g. "3.5%" or "120 ms". */
  readout: string;
  /** Unit for the min/max bounds, so the exact-value box is unambiguous. */
  unit: string;
  /** Explains the stored unit visibly and in `aria-describedby`. */
  hint: string;
  /** Marks paired inputs as invalid when warning >= critical. */
  error?: boolean;
  errorId?: string;
  onChange: (value: number) => void;
}

/**
 * One threshold row: slider for coarse tuning plus min/max labels and an exact
 * numeric box, so a precise value can be typed instead of dragged.
 */
const ThresholdControl: React.FC<ThresholdControlProps> = ({
  id,
  label,
  value,
  min,
  max,
  step,
  tone,
  readout,
  unit,
  hint,
  error = false,
  errorId,
  onChange,
}) => {
  // The exact-value box is uncontrolled on purpose: Chrome reports a partial
  // entry like "0." as an empty string for type="number", and a controlled
  // value would then rewrite the field on every keystroke, making decimals
  // impossible to type. The ref syncs it when the slider moves.
  const exactRef = useRef<HTMLInputElement>(null);

  useEffect(() => {
    const el = exactRef.current;
    if (!el || document.activeElement === el) return;
    if (el.value !== String(value)) el.value = String(value);
  }, [value]);

  const commitExact = () => {
    const el = exactRef.current;
    if (!el) return;
    const parsed = parseFloat(el.value);
    // Keep the stored config inside the slider's bounds even if the number box
    // is typed past them, and revert unparseable text to the last good value.
    const next = Number.isFinite(parsed) ? Math.min(max, Math.max(min, parsed)) : value;
    el.value = String(next);
    if (next !== value) onChange(next);
  };

  // Native range tracks render with the UA's light track; style both engines'
  // tracks so the control reads dark-on-dark and the status colour stays on
  // the thumb only.
  const thumbClass =
    tone === 'warn'
      ? '[&::-webkit-slider-thumb]:bg-amber-400 [&::-moz-range-thumb]:bg-amber-400'
      : '[&::-webkit-slider-thumb]:bg-rose-400 [&::-moz-range-thumb]:bg-rose-400';
  const rangeClass = [
    'w-full h-6 min-h-6 cursor-pointer appearance-none bg-transparent',
    '[&::-webkit-slider-runnable-track]:h-1 [&::-webkit-slider-runnable-track]:rounded-sm [&::-webkit-slider-runnable-track]:bg-[var(--color-track)]',
    '[&::-moz-range-track]:h-1 [&::-moz-range-track]:rounded-sm [&::-moz-range-track]:bg-[var(--color-track)]',
    '[&::-webkit-slider-thumb]:appearance-none [&::-webkit-slider-thumb]:mt-[-6px] [&::-webkit-slider-thumb]:h-4 [&::-webkit-slider-thumb]:w-4 [&::-webkit-slider-thumb]:rounded-full [&::-webkit-slider-thumb]:border-0',
    '[&::-moz-range-thumb]:h-4 [&::-moz-range-thumb]:w-4 [&::-moz-range-thumb]:rounded-full [&::-moz-range-thumb]:border-0',
    thumbClass,
  ].join(' ');

  const withUnit = (bound: number) => (unit ? `${bound} ${unit}` : String(bound));
  const hintId = `${id}-hint`;
  const describedBy = [hintId, error && errorId ? errorId : ''].filter(Boolean).join(' ') || undefined;

  return (
    <div
      className={`p-4 rounded-md bg-slate-800/40 border space-y-2.5 ${
        error ? 'border-rose-500/60' : 'border-slate-700/60'
      }`}
    >
      <div className="flex items-center justify-between gap-3">
        <label htmlFor={id} className="text-slate-300 font-medium">
          {label}
        </label>
        <span className={`font-bold ${tone === 'warn' ? 'text-amber-400' : 'text-rose-400'}`}>
          {readout}
        </span>
      </div>

      <input
        id={id}
        type="range"
        min={min}
        max={max}
        step={step}
        value={value}
        aria-valuetext={readout}
        aria-invalid={error || undefined}
        aria-describedby={describedBy}
        onChange={(e) => onChange(parseFloat(e.target.value))}
        className={rangeClass}
      />

      <div className="flex items-center justify-between gap-2 pt-1">
        <span className="text-[10px] font-mono text-slate-400">{withUnit(min)}</span>
        <input
          ref={exactRef}
          type="number"
          min={min}
          max={max}
          step={step}
          defaultValue={value}
          aria-label={`${label} exact value`}
          aria-invalid={error || undefined}
          aria-describedby={describedBy}
          onBlur={commitExact}
          onKeyDown={(e) => {
            if (e.key === 'Enter') e.currentTarget.blur();
          }}
          className={`w-24 bg-slate-900 border rounded-md px-2 py-1 min-h-6 text-right font-mono tabular-nums text-xs text-slate-200 focus:border-cyan-500 ${
            error ? 'border-rose-500/70' : 'border-[var(--color-control-border)]'
          }`}
        />
        <span className="text-[10px] font-mono text-slate-400">{withUnit(max)}</span>
      </div>
      <p id={hintId} className="text-[11px] font-mono text-slate-400">
        Range {withUnit(min)}–{withUnit(max)} ({hint})
      </p>
    </div>
  );
};

export const SettingsView: React.FC = () => {
  const { config, updateConfigState, addToast, persistToasts, setPersistToasts } = useApp();
  const [activeTab, setActiveTab] = useState<'thresholds' | 'display'>('thresholds');

  if (!config) {
    return (
      <div className="p-12 flex justify-center">
        <LoadingSpinner message="Loading configuration from BadgerDB…" />
      </div>
    );
  }

  return (
    <SettingsForm
      key={JSON.stringify(config)}
      savedConfig={config}
      activeTab={activeTab}
      setActiveTab={setActiveTab}
      onSaved={updateConfigState}
      addToast={addToast}
      persistToasts={persistToasts}
      setPersistToasts={setPersistToasts}
    />
  );
};

interface SettingsFormProps {
  savedConfig: UISettings;
  activeTab: 'thresholds' | 'display';
  setActiveTab: (tab: 'thresholds' | 'display') => void;
  onSaved: (cfg: UISettings) => void;
  addToast: (type: 'success' | 'error' | 'warning' | 'info', message: string) => void;
  persistToasts: boolean;
  setPersistToasts: (persist: boolean) => void;
}

const SettingsForm: React.FC<SettingsFormProps> = ({
  savedConfig,
  activeTab,
  setActiveTab,
  onSaved,
  addToast,
  persistToasts,
  setPersistToasts,
}) => {
  const [formData, setFormData] = useState<UISettings>(savedConfig);
  const [saving, setSaving] = useState<boolean>(false);

  const handleThresholdChange = (key: keyof UISettings['thresholds'], val: number) => {
    setFormData((prev) => ({
      ...prev,
      thresholds: {
        ...prev.thresholds,
        [key]: val,
      },
    }));
  };

  const handleDisplayChange = (key: keyof UISettings['display'], val: boolean) => {
    setFormData((prev) => ({
      ...prev,
      display: {
        ...prev.display,
        [key]: val,
      },
    }));
  };

  const handleSave = async () => {
    setSaving(true);
    try {
      const updated = await api.updateConfig(formData);
      setFormData(updated);
      onSaved(updated);
      addToast('success', 'Configuration saved');
    } catch (err: any) {
      addToast('error', `Save failed: ${err.message}`);
    } finally {
      setSaving(false);
    }
  };

  const errRateInvalid = formData.thresholds.errorRateWarning >= formData.thresholds.errorRateCritical;
  const latencyInvalid = formData.thresholds.latencyWarning >= formData.thresholds.latencyCritical;
  const cpuInvalid = formData.thresholds.cpuWarning >= formData.thresholds.cpuCritical;
  const memInvalid = formData.thresholds.memoryWarning >= formData.thresholds.memoryCritical;

  const thresholdErrors: string[] = [];
  if (errRateInvalid) thresholdErrors.push('Error Rate Warning must be below Critical.');
  if (latencyInvalid) thresholdErrors.push('P95 Latency Warning must be below Critical.');
  if (cpuInvalid) thresholdErrors.push('CPU Limit Warning must be below Critical.');
  if (memInvalid) thresholdErrors.push('Memory Limit Warning must be below Critical.');

  // The page h1 names the view, so no title card repeats it; the form reports
  // instead whether it still matches the persisted config.
  const isDirty = isConfigDirty(savedConfig, formData);

  return (
    <div className="flex min-h-full flex-col">
      <div className="p-4 lg:p-8 pb-6 max-w-5xl w-full mx-auto space-y-6 flex-1">
        {/* Tabs */}
        <Tabs
          idBase="settings"
          label="Settings sections"
          activeTab={activeTab}
          onChange={setActiveTab}
          className="flex items-center gap-2 border-b border-slate-800 pb-2 text-xs font-medium"
          tabs={[
            {
              id: 'thresholds',
              label: 'Alert Thresholds',
              icon: <Activity className="w-4 h-4" aria-hidden="true" />,
            },
            {
              id: 'display',
              label: 'Display',
              icon: <Layers className="w-4 h-4" aria-hidden="true" />,
            },
          ]}
        />

        {/* Thresholds & ML Parameters Tab */}
        {activeTab === 'thresholds' && (
          <TabPanel idBase="settings" tabId="thresholds" className="space-y-6">
            <div className="p-6 rounded-md bg-slate-900/60 border border-slate-800 space-y-5">
              <h3 className="text-xs font-bold uppercase tracking-wider text-slate-300">
                Golden Signals Thresholds (RED Alerts)
              </h3>

              <div className="grid grid-cols-1 md:grid-cols-2 gap-6 text-xs font-mono">
                <ThresholdControl
                  id="error-rate-warning"
                  label="Error Rate Warning"
                  value={formData.thresholds.errorRateWarning}
                  min={0}
                  max={0.2}
                  step={0.005}
                  tone="warn"
                  readout={`${(formData.thresholds.errorRateWarning * 100).toFixed(1)}%`}
                  unit=""
                  hint="fraction of requests, 0.2 = 20%"
                  error={errRateInvalid}
                  errorId="settings-threshold-errors"
                  onChange={(val) => handleThresholdChange('errorRateWarning', val)}
                />

                <ThresholdControl
                  id="error-rate-critical"
                  label="Error Rate Critical"
                  value={formData.thresholds.errorRateCritical}
                  min={0.01}
                  max={0.5}
                  step={0.01}
                  tone="crit"
                  readout={`${(formData.thresholds.errorRateCritical * 100).toFixed(1)}%`}
                  unit=""
                  hint="fraction of requests, 0.5 = 50%"
                  error={errRateInvalid}
                  errorId="settings-threshold-errors"
                  onChange={(val) => handleThresholdChange('errorRateCritical', val)}
                />

                <ThresholdControl
                  id="latency-warning"
                  label="P95 Latency Warning"
                  value={formData.thresholds.latencyWarning}
                  min={0.05}
                  max={2}
                  step={0.05}
                  tone="warn"
                  readout={`${(formData.thresholds.latencyWarning * 1000).toFixed(0)} ms`}
                  unit="s"
                  hint="stored in seconds"
                  error={latencyInvalid}
                  errorId="settings-threshold-errors"
                  onChange={(val) => handleThresholdChange('latencyWarning', val)}
                />

                <ThresholdControl
                  id="latency-critical"
                  label="P95 Latency Critical"
                  value={formData.thresholds.latencyCritical}
                  min={0.2}
                  max={5}
                  step={0.1}
                  tone="crit"
                  readout={`${(formData.thresholds.latencyCritical * 1000).toFixed(0)} ms`}
                  unit="s"
                  hint="stored in seconds"
                  error={latencyInvalid}
                  errorId="settings-threshold-errors"
                  onChange={(val) => handleThresholdChange('latencyCritical', val)}
                />
              </div>
            </div>

            <div className="p-6 rounded-md bg-slate-900/60 border border-slate-800 space-y-5">
              <h3 className="text-xs font-bold uppercase tracking-wider text-slate-300">
                Cluster Resource Thresholds (CPU &amp; Memory)
              </h3>

              <div className="grid grid-cols-1 md:grid-cols-2 gap-6 text-xs font-mono">
                <ThresholdControl
                  id="cpu-warning"
                  label="CPU Limit Warning"
                  value={formData.thresholds.cpuWarning}
                  min={0.1}
                  max={0.95}
                  step={0.05}
                  tone="warn"
                  readout={`${(formData.thresholds.cpuWarning * 100).toFixed(0)}%`}
                  unit=""
                  hint="fraction of pod CPU limit, 0.7 = 70%"
                  error={cpuInvalid}
                  errorId="settings-threshold-errors"
                  onChange={(val) => handleThresholdChange('cpuWarning', val)}
                />

                <ThresholdControl
                  id="cpu-critical"
                  label="CPU Limit Critical"
                  value={formData.thresholds.cpuCritical}
                  min={0.2}
                  max={1.0}
                  step={0.05}
                  tone="crit"
                  readout={`${(formData.thresholds.cpuCritical * 100).toFixed(0)}%`}
                  unit=""
                  hint="fraction of pod CPU limit, 0.9 = 90%"
                  error={cpuInvalid}
                  errorId="settings-threshold-errors"
                  onChange={(val) => handleThresholdChange('cpuCritical', val)}
                />

                <ThresholdControl
                  id="memory-warning"
                  label="Memory Limit Warning"
                  value={formData.thresholds.memoryWarning}
                  min={0.1}
                  max={0.95}
                  step={0.05}
                  tone="warn"
                  readout={`${(formData.thresholds.memoryWarning * 100).toFixed(0)}%`}
                  unit=""
                  hint="fraction of pod memory limit, 0.7 = 70%"
                  error={memInvalid}
                  errorId="settings-threshold-errors"
                  onChange={(val) => handleThresholdChange('memoryWarning', val)}
                />

                <ThresholdControl
                  id="memory-critical"
                  label="Memory Limit Critical"
                  value={formData.thresholds.memoryCritical}
                  min={0.2}
                  max={1.0}
                  step={0.05}
                  tone="crit"
                  readout={`${(formData.thresholds.memoryCritical * 100).toFixed(0)}%`}
                  unit=""
                  hint="fraction of pod memory limit, 0.9 = 90%"
                  error={memInvalid}
                  errorId="settings-threshold-errors"
                  onChange={(val) => handleThresholdChange('memoryCritical', val)}
                />
              </div>
            </div>
          </TabPanel>
        )}

        {/* Display & Overlays Tab */}
        {activeTab === 'display' && (
          <TabPanel
            idBase="settings"
            tabId="display"
            className="p-6 rounded-md bg-slate-900/60 border border-slate-800 space-y-4"
          >
            <h3 className="text-xs font-bold uppercase tracking-wider text-slate-300">
              UI &amp; Telemetry Display Toggles
            </h3>

            <div className="space-y-3 font-mono text-xs">
              <label className="flex items-center justify-between p-3.5 rounded-md bg-slate-800/40 border border-slate-700/60 cursor-pointer hover:bg-slate-800/60 transition-colors">
                <div>
                  <span className="text-slate-200 font-medium block">Show Protocol Statistics</span>
                  <span className="text-[11px] text-slate-400">Display protocol labels (gRPC, HTTP/1.1) on topology edges and HTTP/RPC method badges in endpoint lists</span>
                </div>
                <input
                  id="display-show-protocol"
                  name="showProtocolStats"
                  type="checkbox"
                  checked={formData.display.showProtocolStats}
                  onChange={(e) => handleDisplayChange('showProtocolStats', e.target.checked)}
                  className="w-5 h-5 accent-cyan-400 rounded cursor-pointer"
                />
              </label>

              <label className="flex items-center justify-between p-3.5 rounded-md bg-slate-800/40 border border-slate-700/60 cursor-pointer hover:bg-slate-800/60 transition-colors">
                <div>
                  <span className="text-slate-200 font-medium block">Show Kubernetes Metadata</span>
                  <span className="text-[11px] text-slate-400">Show pod and worker node metadata in trace span details and pod badges in log streams</span>
                </div>
                <input
                  id="display-show-k8s"
                  name="showK8sMetadata"
                  type="checkbox"
                  checked={formData.display.showK8sMetadata}
                  onChange={(e) => handleDisplayChange('showK8sMetadata', e.target.checked)}
                  className="w-5 h-5 accent-cyan-400 rounded cursor-pointer"
                />
              </label>

              <label className="flex items-center justify-between p-3.5 rounded-md bg-slate-800/40 border border-slate-700/60 cursor-pointer hover:bg-slate-800/60 transition-colors">
                <div>
                  <span className="text-slate-200 font-medium block">Show Live Annotations</span>
                  <span className="text-[11px] text-slate-400">Highlight nodes exceeding the P95 latency warning threshold on the topology graph and minimap</span>
                </div>
                <input
                  id="display-show-annotations"
                  name="showAnnotations"
                  type="checkbox"
                  checked={formData.display.showAnnotations}
                  onChange={(e) => handleDisplayChange('showAnnotations', e.target.checked)}
                  className="w-5 h-5 accent-cyan-400 rounded cursor-pointer"
                />
              </label>

              <label className="flex items-center justify-between p-3.5 rounded-md bg-slate-800/40 border border-slate-700/60 cursor-pointer hover:bg-slate-800/60 transition-colors">
                <div>
                  <span className="text-slate-200 font-medium block">Keep Toast Notifications Open</span>
                  <span className="text-[11px] text-slate-400">Disable automatic dismissal for info and success toast notifications (browser preference)</span>
                </div>
                <input
                  id="display-persist-toasts"
                  name="persistToasts"
                  type="checkbox"
                  checked={persistToasts}
                  onChange={(e) => setPersistToasts(e.target.checked)}
                  className="w-5 h-5 accent-cyan-400 rounded cursor-pointer"
                />
              </label>
            </div>
          </TabPanel>
        )}
      </div>

      {/* Save bar — pinned to the viewport bottom while the form scrolls, so
          the dirty state and the single save action stay in reach. */}
      <div className="sticky bottom-0 z-10 mt-auto px-4 lg:px-8 py-3 bg-slate-950 border-t border-slate-800">
        <div className="max-w-5xl mx-auto flex flex-wrap items-center justify-between gap-3">
          {thresholdErrors.length > 0 ? (
            <ul id="settings-threshold-errors" role="alert" className="text-xs font-mono text-rose-300 space-y-0.5">
              {thresholdErrors.map((errMsg) => (
                <li key={errMsg}>{errMsg}</li>
              ))}
            </ul>
          ) : (
            <p className="text-xs font-mono" role="status">
              {isDirty ? (
                <span className="text-amber-400">Unsaved changes</span>
              ) : (
                <span className="text-slate-400">All changes saved</span>
              )}
            </p>
          )}

          <button
            type="button"
            onClick={handleSave}
            disabled={saving || !isDirty || thresholdErrors.length > 0}
            className={`btn-press flex items-center gap-2 px-4 py-2 min-h-6 rounded-md font-bold text-xs ${
              saving || !isDirty || thresholdErrors.length > 0
                ? 'bg-slate-800 text-slate-400 cursor-not-allowed'
                : 'bg-cyan-500 text-slate-950 hover:bg-cyan-400'
            }`}
          >
            {saving ? <Loader2 className="w-4 h-4 animate-spin" aria-hidden="true" /> : <Save className="w-4 h-4" aria-hidden="true" />}
            <span>{saving ? 'Saving…' : 'Save Changes'}</span>
          </button>
        </div>
      </div>
    </div>
  );
};
