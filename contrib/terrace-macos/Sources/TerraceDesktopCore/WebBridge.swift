import Foundation

public enum WebBridge {
    private static func literal(_ text: String) -> String {
        String(decoding: try! JSONEncoder().encode(text), as: UTF8.self)
    }

    // Register before Terrace creates its socket. v1.3.1 gives Notification
    // a request tag but no URL. Keep just the corresponding deep link.
    public static func start(server: URL, permission: String) -> String {
        #"""
        (() => {
          if (location.origin !== new URL(\#(literal(server.absoluteString))).origin) return;
          const handler = window.webkit?.messageHandlers?.terraceDesktop;
          if (!handler) return;
          const post = message => handler.postMessage(message);
          let permission = \#(literal(permission));
          window.__terracePermission = value => { permission = value; };
          const targets = new Map(), notes = new Map();
          window.__terraceClick = tag => {
            const note = notes.get(tag);
            if (!note || typeof note.onclick !== "function") return false;
            note.onclick(new Event("click"));
            return true;
          };
          let pendingRequest;
          class Notification {
            static get permission() { return permission; }
            static async requestPermission(callback) {
              pendingRequest ??= post({type: "permission"}).catch(() => "denied");
              permission = await pendingRequest;
              pendingRequest = null;
              callback?.(permission);
              return permission;
            }
            constructor(title, options = {}) {
              if (permission !== "granted") throw new Error("Notifications not authorized");
              this.tag = String(options.tag || crypto.randomUUID?.() || Math.random());
              this.title = String(title);
              this.body = String(options.body || "");
              const url = options.data?.url || options.url || targets.get(this.tag) || location.href;
              notes.set(this.tag, this);
              if (notes.size > 128) notes.delete(notes.keys().next().value);
              post({type: "notify", title: this.title, body: this.body, url: String(url), tag: this.tag}).catch(() => {});
            }
            close() { notes.delete(this.tag); }
          }
          Object.defineProperty(window, "Notification", {value: Notification, configurable: true});

          if (!window.WebSocket) return;
          window.WebSocket = new Proxy(window.WebSocket, {
            construct(target, args, receiver) {
              const socket = Reflect.construct(target, args, receiver);
              socket.addEventListener("message", event => {
                if (typeof event.data !== "string" || !event.data.includes('"thread.updated"')) return;
                try {
                  const {type, data} = JSON.parse(event.data);
                  const thread = data?.thread, request = thread?.pending_request;
                  const project = thread?.project_id || data?.project_id;
                  if (type !== "thread.updated" || !request?.id || !project || !thread.id) return;
                  const url = new URL(location.href);
                  url.searchParams.set("project", project);
                  url.hash = "thread/" + encodeURIComponent(thread.id);
                  targets.set("terrace-" + request.id + "/" + (request.source_message_id || ""), url.href);
                  if (targets.size > 128) targets.delete(targets.keys().next().value);
                } catch {}
              });
              return socket;
            }
          });
        })();
        """#
    }

    public static func end(server: URL) -> String {
        #"""
        (() => {
          if (location.origin !== new URL(\#(literal(server.absoluteString))).origin) return;
          window.terraceDesktop = {version: 1};
          const handler = window.webkit?.messageHandlers?.terraceDesktop;
          if (!handler) return;
          const root = document.getElementById("sidebar") || document.documentElement;
          const post = message => handler.postMessage(message);
          function count(selector, key, unit = false) {
            const amounts = new Map();
            for (const el of root.querySelectorAll(selector)) {
              const id = el.closest("[data-" + key + "-id]")?.getAttribute("data-" + key + "-id") || el;
              amounts.set(id, unit ? 1 : parseInt(el.textContent, 10) || 0);
            }
            return [...amounts.values()].reduce((a, b) => a + b, 0);
          }
          let pending = false, last;
          function update() {
            pending = false;
            const unread = count(".unread-badge", "thread");
            // v1.3.1 sets both the Tasks count and the title from all projects.
            const tasks = document.getElementById("sidebar-tasks-badges");
            const attention = tasks
              ? Number(tasks.querySelector(".sidebar-tasks-attention")?.textContent || 0)
              : Number(document.title.match(/^\((\d+)\)/)?.[1] || 0) ||
                Math.max(count(".project-attention-count", "project"),
                  count("#attention-workers [data-thread-id], .attention-thread-link, .thread-item .waiting_user", "thread", true));
            const key = unread + "/" + attention;
            if (last === key) return;
            last = key;
            post({type: "badge", unread, attention}).catch(() => {});
          }
          const observer = new MutationObserver(() => {
            if (!pending) { pending = true; setTimeout(update, 180); }
          });
          observer.observe(document.head, {childList: true, subtree: true, characterData: true});
          observer.observe(root, {
            childList: true, subtree: true, characterData: true, attributes: true, attributeFilter: ["class"]
          });
          update();
        })();
        """#
    }
}
