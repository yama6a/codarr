import { api, unwrap } from '../client';
import { toast, type Toast } from '../../components/ui/Toast';

const notFound = {
  type: 'about:blank',
  title: 'Not Found',
  status: 404,
  detail: 'get job 4: store: not found',
  instance: '/api/jobs/4',
  code: 'not_found',
};

function getJob(body: string, init: ResponseInit) {
  return api.GET('/api/jobs/{id}', {
    params: { path: { id: 4 } },
    baseUrl: 'http://localhost',
    fetch: () => Promise.resolve(new Response(body, init)),
  });
}

describe('a failed request', () => {
  let toasts: Toast[];
  let unsubscribe: () => void;

  beforeEach(() => {
    toasts = [];
    unsubscribe = toast.subscribe((next) => toasts.push(next));
  });

  afterEach(() => unsubscribe());

  it.each([
    ['the detail', notFound, 'get job 4: store: not found'],
    ['the title when there is no detail', { ...notFound, detail: null }, 'Not Found'],
  ])('shows %s of the problem', async (_, problem, text) => {
    const request = getJob(JSON.stringify(problem), {
      status: problem.status,
      headers: { 'Content-Type': 'application/problem+json' },
    });

    await expect(unwrap(request)).rejects.toThrow(text);
    expect(toasts.map((shown) => shown.description)).toEqual([text]);
  });

  it('shows the status line when the answer is not JSON', async () => {
    const { response } = await getJob('<html>', { status: 502, statusText: 'Bad Gateway' });

    expect(response.status).toBe(502);
    expect(toasts.map((shown) => shown.description)).toEqual(['502 Bad Gateway']);
  });
});
