/**
 * 云 Harness 平台 TypeScript SDK（轻量版，基于 fetch）。
 *
 * 用法：
 *   import { HarnessClient } from './client';
 *   const client = new HarnessClient({ baseUrl: 'http://localhost:8080/v1', token: process.env.HARNESS_API_KEY! });
 *   const session = await client.createSession('group:123');
 *   const run = await client.createRun(session.id, { message: '你好', wait: true });
 *   for await (const ev of client.streamEvents(session.id)) { ... }
 */

export interface Session {
  id: string;
  tenant_id: string;
  app_id: string;
  session_key: string;
  status: string;
  sandbox_id?: string;
  workspace_dir?: string;
  harness_session_id?: string;
  created_at: number;
  updated_at: number;
}

export interface Run {
  id: string;
  session_id: string;
  status: string;
  input_json: string;
  result_json?: string;
  error?: string;
  created_at: number;
  updated_at: number;
}

export interface PlatformEvent {
  seq: number;
  type: string;
  run_id?: string;
  data: unknown;
  created_at: number;
}

export interface ClientOptions {
  baseUrl: string;
  token: string;
  fetchImpl?: typeof fetch;
}

export class HarnessApiError extends Error {
  constructor(
    public status: number,
    public code: string,
    public type: string,
    message: string,
    public requestId?: string,
  ) {
    super(`Harness API error (${status}, ${code}): ${message}`);
  }
}

export class HarnessClient {
  private readonly baseUrl: string;
  private readonly token: string;
  private readonly fetchImpl: typeof fetch;

  constructor(opts: ClientOptions) {
    this.baseUrl = opts.baseUrl.replace(/\/+$/, '');
    this.token = opts.token;
    this.fetchImpl = opts.fetchImpl ?? fetch;
  }

  private async request<T>(method: string, path: string, body?: unknown, headers: Record<string, string> = {}): Promise<T> {
    const res = await this.fetchImpl(`${this.baseUrl}${path}`, {
      method,
      headers: {
        Authorization: `Bearer ${this.token}`,
        ...(body !== undefined ? { 'Content-Type': 'application/json' } : {}),
        ...headers,
      },
      body: body !== undefined ? JSON.stringify(body) : undefined,
    });
    const text = await res.text();
    const json = text ? JSON.parse(text) : {};
    if (!res.ok) {
      throw new HarnessApiError(res.status, json.code ?? 'ERROR', json.type ?? 'api_error', json.message ?? text, json.request_id);
    }
    return json.data as T;
  }

  async createSession(sessionKey: string, metadata?: Record<string, unknown>): Promise<Session> {
    return this.request<Session>('POST', '/sessions', { session_key: sessionKey, ...(metadata ? { metadata } : {}) });
  }

  async getSession(id: string): Promise<Session> {
    return this.request<Session>('GET', `/sessions/${encodeURIComponent(id)}`);
  }

  async stopSession(id: string): Promise<Session> {
    return this.request<Session>('DELETE', `/sessions/${encodeURIComponent(id)}`);
  }

  async createRun(sessionId: string, opts: { message: string; wait?: boolean; idempotencyKey?: string }): Promise<Run> {
    const q = opts.wait ? '?wait=true' : '';
    const headers: Record<string, string> = {};
    if (opts.idempotencyKey) headers['Idempotency-Key'] = opts.idempotencyKey;
    return this.request<Run>(
      'POST',
      `/sessions/${encodeURIComponent(sessionId)}/runs${q}`,
      { message: opts.message },
      headers,
    );
  }

  async getRun(id: string): Promise<Run> {
    return this.request<Run>('GET', `/runs/${encodeURIComponent(id)}`);
  }

  async cancelRun(id: string): Promise<Run> {
    return this.request<Run>('POST', `/runs/${encodeURIComponent(id)}/cancel`, {});
  }

  async *streamEvents(sessionId: string, opts?: { lastEventId?: number; signal?: AbortSignal }): AsyncGenerator<PlatformEvent> {
    const headers: Record<string, string> = { Authorization: `Bearer ${this.token}` };
    if (opts?.lastEventId) headers['Last-Event-ID'] = String(opts.lastEventId);
    const res = await this.fetchImpl(`${this.baseUrl}/sessions/${encodeURIComponent(sessionId)}/events`, {
      method: 'GET',
      headers,
      signal: opts?.signal,
    });
    if (!res.ok || !res.body) throw new HarnessApiError(res.status, 'STREAM_ERROR', 'stream_error', 'Failed to open SSE stream');

    const reader = res.body.getReader();
    const decoder = new TextDecoder();
    let buffer = '';
    try {
      while (true) {
        const { value, done } = await reader.read();
        if (done) break;
        buffer += decoder.decode(value, { stream: true });
        let idx: number;
        while ((idx = buffer.indexOf('\n\n')) >= 0) {
          const block = buffer.slice(0, idx);
          buffer = buffer.slice(idx + 2);
          for (const line of block.split('\n')) {
            if (line.startsWith('data: ')) {
              yield JSON.parse(line.slice(6)) as PlatformEvent;
            }
          }
        }
      }
    } finally {
      await reader.cancel().catch(() => undefined);
    }
  }
}
