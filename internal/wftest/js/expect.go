package js

// expectSource defines the global expect. It is plain JavaScript run after
// script.Deny; a failure throws an AssertionError naming expected and
// received values.
const expectSource = `(function (g) {
  function fmt(v) {
    if (v === undefined) { return "undefined"; }
    if (typeof v === "function") { return "[function]"; }
    try {
      var s = JSON.stringify(v);
      return s === undefined ? String(v) : s;
    } catch (e) { return String(v); }
  }
  function eq(a, b) {
    if (a === b) { return true; }
    if (typeof a === "number" && typeof b === "number") { return a !== a && b !== b; }
    if (a === null || b === null || typeof a !== "object" || typeof b !== "object") { return false; }
    if (Array.isArray(a) !== Array.isArray(b)) { return false; }
    var ka = Object.keys(a), kb = Object.keys(b);
    if (ka.length !== kb.length) { return false; }
    return ka.every(function (k) {
      return Object.prototype.hasOwnProperty.call(b, k) && eq(a[k], b[k]);
    });
  }
  function match(a, sub) {
    if (Array.isArray(sub)) {
      return Array.isArray(a) && a.length === sub.length && sub.every(function (s, i) { return match(a[i], s); });
    }
    if (sub !== null && typeof sub === "object") {
      if (a === null || typeof a !== "object") { return false; }
      return Object.keys(sub).every(function (k) { return match(a[k], sub[k]); });
    }
    return eq(a, sub);
  }
  function contains(a, x) {
    if (typeof a === "string") { return typeof x === "string" && a.indexOf(x) >= 0; }
    if (Array.isArray(a)) { return a.some(function (e) { return eq(e, x); }); }
    return false;
  }
  function fail(msg) {
    var e = new Error(msg);
    e.name = "AssertionError";
    throw e;
  }
  g.expect = function (actual) {
    function matchers(negate) {
      function check(ok, what, expected) {
        if (ok === negate) {
          fail("expected " + fmt(actual) + (negate ? " not " : " ") + what +
            (arguments.length > 2 ? " " + fmt(expected) : ""));
        }
      }
      return {
        toBe: function (e) { check(Object.is(actual, e), "to be", e); },
        toEqual: function (e) { check(eq(actual, e), "to equal", e); },
        toContain: function (e) { check(contains(actual, e), "to contain", e); },
        toMatchObject: function (e) { check(match(actual, e), "to match object", e); },
        toBeTruthy: function () { check(!!actual, "to be truthy"); },
        toThrow: function (e) {
          if (typeof actual !== "function") { fail("expected a function for toThrow, received " + fmt(actual)); }
          var thrown = false, msg = "";
          try { actual(); } catch (err) {
            thrown = true;
            msg = err && err.message !== undefined ? String(err.message) : String(err);
          }
          var ok = thrown && (e === undefined || msg.indexOf(String(e)) >= 0);
          if (ok === negate) {
            fail("expected function " + (negate ? "not " : "") + "to throw" +
              (e === undefined ? "" : " " + fmt(e)) + (thrown ? ", it threw " + fmt(msg) : ", it did not throw"));
          }
        }
      };
    }
    var m = matchers(false);
    m.not = matchers(true);
    return m;
  };
})(this);`

// expectSrcName names the expect program, so stack frames in it are skipped
// when a failure is attributed to a line of a test file.
const expectSrcName = "orc:expect"
