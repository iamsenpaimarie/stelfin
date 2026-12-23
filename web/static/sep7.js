// Hands an envelope to a wallet app on a phone, over SEP-7.
//
// A phone has no browser extension, so signing from one used to mean copying
// the envelope into a wallet and pasting the result back. SEP-7 replaces that
// with a web+stellar:tx link, shown also as a QR code for a phone looking at
// a laptop screen. The wallet signs and POSTs the envelope to a callback rather
// than submitting it: a multisig treasury gathers every signature on one
// envelope, so no single wallet may send it.
//
// The link is built here, from the envelope this page has already re-derived
// and checked, and only after those checks pass. What the server contributes is
// the callback URL, which carries a one-time capability and not the approve
// token: callback URLs are logged by wallets and proxies, and the token is not
// allowed to be.
(function (root, factory) {
  if (typeof module === "object" && module.exports) {
    module.exports = factory;
  } else {
    root.StelfinSep7 = factory(root.qrcode);
  }
})(typeof self !== "undefined" ? self : this, function (qrcode) {
  "use strict";

  // SEP-7 caps msg at 300 characters.
  const MSG_MAX = 300;

  // uri builds a web+stellar:tx request.
  //
  // Every value is percent-encoded with encodeURIComponent, the callback
  // included: SEP-7 wants it as "url:" followed by the URL, and the URL itself
  // has a query string of its own that must survive inside this one.
  function uri({ xdr, callback, passphrase, msg }) {
    if (!xdr) throw new Error("SEP-7 needs an envelope");
    if (!callback) throw new Error("SEP-7 needs a callback here, or the wallet would submit the envelope itself");
    const parts = ["xdr=" + encodeURIComponent(xdr)];
    parts.push("callback=" + encodeURIComponent("url:" + callback));
    if (passphrase) parts.push("network_passphrase=" + encodeURIComponent(passphrase));
    if (msg) parts.push("msg=" + encodeURIComponent(String(msg).slice(0, MSG_MAX)));
    return "web+stellar:tx?" + parts.join("&");
  }

  // matrix encodes text as a QR code, or returns null if it does not fit.
  //
  // A batch envelope can be longer than the largest QR code holds. Null is the
  // signal to leave the QR out and keep the link and the paste box, rather than
  // draw something no camera can read.
  function matrix(text) {
    if (!qrcode) return null;
    let qr;
    try {
      // Type 0 picks the smallest version that fits; level L keeps the most
      // room for data, which is what an envelope needs.
      qr = qrcode(0, "L");
      qr.addData(text, "Byte");
      qr.make();
    } catch (_) {
      return null;
    }
    const size = qr.getModuleCount();
    return { size, dark: (r, c) => qr.isDark(r, c) };
  }

  // draw paints a matrix onto a canvas, with the quiet zone QR readers need.
  function draw(canvas, m, scale) {
    const quiet = 4;
    const px = scale || 4;
    const side = (m.size + quiet * 2) * px;
    canvas.width = side;
    canvas.height = side;
    const ctx = canvas.getContext("2d");
    ctx.fillStyle = "#fff";
    ctx.fillRect(0, 0, side, side);
    ctx.fillStyle = "#000";
    for (let r = 0; r < m.size; r++) {
      for (let c = 0; c < m.size; c++) {
        if (m.dark(r, c)) ctx.fillRect((c + quiet) * px, (r + quiet) * px, px, px);
      }
    }
  }

  return { uri, matrix, draw, MSG_MAX };
});
