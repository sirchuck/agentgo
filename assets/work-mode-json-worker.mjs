import { parseJSONDocument } from './work-mode-json-core.mjs?v=530';

// Large replies are parsed away from the UI thread. The worker is short lived;
// the message's source-preserving document is cached by the viewer afterwards.
self.onmessage = ({ data }) => {
  try {
    self.postMessage({ document: parseJSONDocument(data.raw) });
  } catch (error) {
    self.postMessage({ error: String(error && error.message || error) });
  }
};
