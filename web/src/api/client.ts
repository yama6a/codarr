import createClient, { type Middleware } from 'openapi-fetch';
import { toast } from '../components/ui/Toast';
import type { components, paths } from './schema';

type Problem = components['schemas']['Problem'];

// The Go binary serves the SPA and the API from one origin, so the base is relative. In dev, Vite
// proxies /api to the Go server (vite.config.ts).
const BASE_URL = '/';

// The server sends no detail with a 500, so the title stands in for it.
function problemText(body: unknown): string | undefined {
  const problem = body as Partial<Problem> | null | undefined;
  return problem?.detail ?? problem?.title;
}

async function describe(response: Response): Promise<string> {
  const status = `${response.status} ${response.statusText}`.trim();
  try {
    return problemText(await response.clone().json()) ?? status;
  } catch {
    // Not JSON, or the body was already consumed.
    return status;
  }
}

// Failures raise a toast here so callers only handle the success path.
const reportFailures: Middleware = {
  async onResponse({ response }) {
    if (!response.ok) {
      toast.error(await describe(response));
    }
    return response;
  },
  onError({ error }) {
    toast.error(error instanceof Error ? error.message : String(error), 'Network error');
  },
};

export const api = createClient<paths>({ baseUrl: BASE_URL });
api.use(reportFailures);

interface Result<T> {
  data?: T;
  error?: unknown;
}

// Rejects rather than returning `{ data, error }`, so `usePolling` can hold an error state. The
// middleware above has already toasted the detail.
export async function unwrap<T>(promise: Promise<Result<T>>): Promise<T> {
  const { data, error } = await promise;
  if (data === undefined) {
    throw new Error(problemText(error) ?? 'Request failed');
  }
  return data;
}
