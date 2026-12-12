
  // Boot installs these callbacks before any UI events or WebSocket messages.
  let callbacks;

  function registerCallbacks(handlers) {
    callbacks = Object.freeze(handlers);
  }

export { callbacks, registerCallbacks };
