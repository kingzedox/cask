import test from "node:test";
import assert from "node:assert/strict";
import { AminoUnwrapper, CaskVMError, extractABCIError } from "../dist/index.js";

test("unwraps primitives, zero values, and int64 extremes", async () => {
  const unwrapper = new AminoUnwrapper();
  const res = await unwrapper.unwrapEvalResults({
    results: [
      { T: { "@type": "/gno.PrimitiveType", value: "32" } },
      { T: { "@type": "/gno.PrimitiveType", value: "4" }, N: "AQAAAAAAAAA=" },
      { T: { "@type": "/gno.PrimitiveType", value: "16" }, V: { "@type": "/gno.StringValue", value: "cask" } },
      { T: { "@type": "/gno.PrimitiveType", value: "1024" }, N: "/////////38=" },
      { T: { "@type": "/gno.PrimitiveType", value: "65536" }, N: "//////////8=" },
    ],
  });
  assert.deepEqual(res, [0, true, "cask", "9223372036854775807", "18446744073709551615"]);
});

test("unwraps StructValue + SliceValue + RefValue", async () => {
  const resolver = {
    async queryTypeJSON(id) {
      assert.equal(id, "gno.land/r/cask/directory.RealmEntry");
      return {
        "@type": "/gno.StructType",
        Fields: [{ Name: "PkgPath" }, { Name: "Verified" }],
      };
    },
    async queryObjectJSON(oid) {
      assert.equal(oid, "oid:1");
      return {
        "@type": "/gno.ArrayValue",
        List: [
          {
            T: { "@type": "/gno.RefType", ID: "gno.land/r/cask/directory.RealmEntry" },
            V: {
              "@type": "/gno.StructValue",
              Fields: [
                { T: { "@type": "/gno.PrimitiveType", value: "16" }, V: { "@type": "/gno.StringValue", value: "gno.land/r/demo/dice" } },
                { T: { "@type": "/gno.PrimitiveType", value: "4" }, N: "AQAAAAAAAAA=" },
              ],
            },
          },
        ],
      };
    },
  };

  const unwrapper = new AminoUnwrapper(resolver);
  const res = await unwrapper.unwrapEvalResults({
    results: [
      {
        T: { "@type": "/gno.SliceType" },
        V: {
          "@type": "/gno.SliceValue",
          Offset: 0,
          Length: 1,
          Base: { "@type": "/gno.RefValue", ObjectID: "oid:1" },
        },
      },
    ],
  });
  assert.deepEqual(res, [[{ PkgPath: "gno.land/r/demo/dice", Verified: true }]]);
});

test("extracts structured VM error helpers", () => {
  const err = extractABCIError("unauthorized to update", "panic log", "vm/qeval_json", "Count()");
  assert.ok(err instanceof CaskVMError);
  assert.equal(err.isUnauthorized, true);
  assert.equal(err.isOutOfGas, false);
});
