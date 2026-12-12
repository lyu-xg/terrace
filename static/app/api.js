import { API } from "./state.js";


  async function apiJson(path, opts = {}, parse) {
    const headers = new Headers(opts.headers);
    if (!headers.has("Content-Type")) headers.set("Content-Type", "application/json");
    const res = await fetch(API(path), { ...opts, headers });
    const read = async () => parse ? parse(await res.text()) : res.json();
    if (!res.ok) {
      let detail = `${res.status} ${res.statusText}`;
      let data;
      try {
        data = await read();
        detail = data.detail || data.error || detail;
      } catch (_) {}
      throw Object.assign(new Error(detail), { status: res.status, data });
    }
    return read();
  }

export { apiJson };
