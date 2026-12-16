// Unit tests for psl.js. Run: node --test extension/firefox/psl_test.js
"use strict";
const test = require("node:test");
const assert = require("node:assert/strict");
const { registrableDomain } = require("./psl.js");

test("registrableDomain follows the Public Suffix List", () => {
  const cases = {
    "reportfraud.ftc.gov": "ftc.gov",
    "www2.reportfraud.ftc.gov": "ftc.gov",
    "WWW.Example.COM.": "example.com",
    "example.com": "example.com",
    "a.b.example.co.uk": "example.co.uk",
    "co.uk": "co.uk",
    "com": "com",
    "alice.github.io": "alice.github.io",
    "x.alice.github.io": "alice.github.io",
    "github.io": "github.io",
    "foo.bar.ck": "foo.bar.ck",
    "bar.ck": "bar.ck",
    "www.ck": "www.ck",
    "a.www.ck": "www.ck",
    "x.myshopify.com": "x.myshopify.com",
    "form.sitetaint.localhost": "sitetaint.localhost",
    "www2.sitetaint.localhost": "sitetaint.localhost",
    "a.xn--aroport-bya.ci": "a.xn--aroport-bya.ci",
    "127.0.0.1": "127.0.0.1",
    "[::1]": "[::1]",
    "": "",
  };
  for (const [host, want] of Object.entries(cases)) {
    assert.equal(registrableDomain(host), want, host);
  }
});

test("hosts of another site differ", () => {
  assert.notEqual(registrableDomain("ftc.gov.evil.com"), registrableDomain("reportfraud.ftc.gov"));
  assert.notEqual(registrableDomain("bob.github.io"), registrableDomain("alice.github.io"));
  assert.notEqual(registrableDomain("a.co.uk"), registrableDomain("b.co.uk"));
});
