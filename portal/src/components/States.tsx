import type { ComponentChildren } from 'preact';
import { isApiError } from '../api/client';
import type { UnavailableReason } from '../api/types';
import { reasonText } from '../lib/format';
import { Icon } from './Icon';

export function Loading({ label = 'Loading…' }: { label?: string }) {
  return (
    <p class="state state-loading" role="status">
      <span class="spinner" aria-hidden="true" />
      {label}
    </p>
  );
}

export function errorText(error: unknown): string {
  if (isApiError(error)) {
    if (error.code === 'section_unavailable') return reasonText(error.problem.reason);
    if (error.code === 'rate_limited') {
      return `Too many requests from this device. Try again${error.retryAfter ? ` in ${error.retryAfter} seconds` : ' shortly'}.`;
    }
    return error.problem.detail || error.problem.title;
  }
  if (error instanceof TypeError) return "Can't reach the Snug Harbor Mac. Check that you're on its Wi-Fi network.";
  return error instanceof Error ? error.message : 'Something went wrong.';
}

export function ErrorView({
  error,
  retry,
  title = "That didn't work",
  detail,
}: {
  error: unknown;
  retry?: () => void;
  title?: string;
  detail?: string;
}) {
  return (
    <div class="state state-error" role="alert">
      <Icon name="alert" />
      <div>
        <strong>{title}</strong>
        <p>{detail ?? errorText(error)}</p>
        {retry && (
          <button type="button" class="button button-small" onClick={retry}>
            <Icon name="refresh" size={16} /> Try again
          </button>
        )}
      </div>
    </div>
  );
}

export function Unavailable({ reason, title, children }: { reason: UnavailableReason | string | null | undefined; title: string; children?: ComponentChildren }) {
  return (
    <div class="state state-unavailable">
      <Icon name="info" />
      <div>
        <strong>{title}</strong>
        <p>{reasonText(reason)}</p>
        {children}
      </div>
    </div>
  );
}

export function Empty({ children }: { children: ComponentChildren }) {
  return <p class="state state-empty">{children}</p>;
}
