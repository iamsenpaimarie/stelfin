const test = require("node:test");
const assert = require("node:assert");

const qrcode = require("./qrcode-generator.js");
const Sep7 = require("./sep7.js")(qrcode);

const CALLBACK = "https://stelfin.example/v1/proposal/wallet-callback?c=abc-_DEF";
const PASSPHRASE = "Test SDF Network ; September 2015";

// parse reads a web+stellar:tx URI back the way a wallet would.
function parse(uri) {
  assert.ok(uri.startsWith("web+stellar:tx?"), uri);
  const out = {};
  for (const pair of uri.slice("web+stellar:tx?".length).split("&")) {
    const [k, v] = pair.split("=");
    out[k] = decodeURIComponent(v);
  }
  return out;
}

test("the link carries the envelope, the network and a callback, intact", () => {
  // Base64 has + / and =, every one of which means something else in a query.
  const xdr = "AAAA+/==BBBB";
  const got = parse(Sep7.uri({ xdr, callback: CALLBACK, passphrase: PASSPHRASE, msg: "Approve #7" }));
  assert.strictEqual(got.xdr, xdr);
  assert.strictEqual(got.callback, "url:" + CALLBACK);
  assert.strictEqual(got.network_passphrase, PASSPHRASE);
  assert.strictEqual(got.msg, "Approve #7");
});

test("the callback's own query string survives inside the link", () => {
  const uri = Sep7.uri({ xdr: "AAAA", callback: CALLBACK });
  // Unencoded, its ? and = would be read as part of the outer query.
  assert.ok(!uri.includes("?c="), uri);
});

test("there is no link without a callback", () => {
  // Without one, SEP-7 tells the wallet to submit the envelope itself, which a
  // multisig treasury must never have happen with one signature on it.
  assert.throws(() => Sep7.uri({ xdr: "AAAA" }), /callback/);
  assert.throws(() => Sep7.uri({ callback: CALLBACK }), /envelope/);
});

test("msg is cut to what SEP-7 allows", () => {
  const got = parse(Sep7.uri({ xdr: "AAAA", callback: CALLBACK, msg: "x".repeat(500) }));
  assert.strictEqual(got.msg.length, Sep7.MSG_MAX);
});

test("a link that fits becomes a QR code", () => {
  const m = Sep7.matrix(Sep7.uri({ xdr: "A".repeat(400), callback: CALLBACK, passphrase: PASSPHRASE }));
  assert.ok(m, "expected a QR code");
  assert.ok(m.size >= 21);
  assert.strictEqual(typeof m.dark(0, 0), "boolean");
});

test("a link too long for any QR code gives none, and the page falls back", () => {
  assert.strictEqual(Sep7.matrix("A".repeat(4000)), null);
});

test("with no QR library loaded there is no QR code, not an exception", () => {
  const bare = require("./sep7.js")(undefined);
  assert.strictEqual(bare.matrix("hello"), null);
});
