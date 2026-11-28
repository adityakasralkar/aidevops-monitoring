import type { StatusTone } from '../../components/ui/StatusDot'
import type { DiagnosisStatus } from '../../lib/types'

/** How each diagnosis status is shown. */
export const diagnosisLabel: Record<DiagnosisStatus, { text: string; tone: StatusTone }> = {
  PENDING: { text: 'AI pending', tone: 'quiet' },
  COMPLETED: { text: 'Diagnosed', tone: 'ok' },
  FAILED: { text: 'Diagnosis failed', tone: 'error' },
}

/** Names of the built-in rules that give the model a first clue. */
const findingLabel: Record<string, string> = {
  connection_pool_exhaustion: 'connection pool exhausted',
  memory_leak: 'memory leak',
  nil_dereference: 'nil or undefined value',
  slow_dependency: 'slow dependency',
}

export function findingName(rule: string): string {
  return findingLabel[rule] ?? rule.replaceAll('_', ' ')
}
