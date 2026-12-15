import assert from "node:assert/strict";
import test from "node:test";
import { displayMessageText } from "./message-display.ts";

// decodeEntities 借 textarea 解实体；这里的用例不含实体，原样返回即可。
globalThis.document ??= {
  createElement: () => {
    let value = "";
    return {
      set innerHTML(html) {
        value = html;
      },
      get value() {
        return value;
      },
    };
  },
};

test("quote and at markers render as readable text in both new and legacy forms", () => {
  assert.equal(displayMessageText("<quote id='123456'/>好的 <at name='小明'>10001</at> 来了"), "[回复] 好的 @小明 来了");
  assert.equal(displayMessageText("<at>10002</at> 在吗"), "@10002 在吗");
  assert.equal(displayMessageText('<diana-quote id="123456"/>旧引用 <diana-at id="10003"/>'), "[回复] 旧引用 @10003");
});
