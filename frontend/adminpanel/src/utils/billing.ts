// Keep decimal strings from the journal exact. Aggregate API values arrive
// as numbers, so use a compact representation for sub-cent billings.
export function billingUSD(value: number | string | null | undefined): string {
  if (typeof value === 'string') return /^\d+(?:\.\d+)?$/.test(value) ? '$' + value : '???';
  if (value == null || !Number.isFinite(value)) return '???';
  if (value !== 0 && Math.abs(value) < 1e-8) return '$' + value.toExponential(3);
  return '$' + value.toLocaleString('en-US', { minimumFractionDigits: 2, maximumFractionDigits: 8 });
}
