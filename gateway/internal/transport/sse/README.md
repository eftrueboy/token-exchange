# transport/sse

纯 SSE 协议行读取包，不依赖 HTTP、业务契约、模块实现或 Prometheus，也不解释业务终态。

## 用法

```go
r := sse.NewReader(src)
for {
    line, err := r.Read()
    if len(line.Raw) > 0 {
        // 先原样转发 line.Raw；按需读取 line.HasUsage / line.Usage / line.Done
    }
    if err != nil {
        // 包括 io.EOF 或底层读取错误；最后一行无换行时仍已随 line 返回
        break
    }
}
```

- `Line.Raw` 是底层读取到的原始字节，包含行尾换行符（如存在），不做改写或截断。
- `Line.Usage` / `Line.HasUsage`：`data:` 行中的 JSON 对象含非 `null` 的 `usage` 字段时提取其原始 JSON；`usage` 为 `null`、缺失或 JSON 非法时 `HasUsage=false`，不伪造。
- `Line.Done`：仅当单行 `data: [DONE]`（允许首尾空白与 `\r\n`）时为 `true`。
- 空白、注释（`:` 开头）、其他 SSE 字段、非 JSON `data:` 行均原样返回，所有协议标志为 `false`。
- 最后一行没有换行符时，`Read()` 同时返回该行与 `io.EOF`，调用方先处理行再结束。
- 使用 `bufio.Reader.ReadBytes('\n')`，不使用 `bufio.Scanner`，不存在单行长度上限。

## 当前限制

当前仅支持单行 `data:`。按 SSE 规范将连续多行 `data:` 合并为一个事件的多行语义属于后续协议扩展，不在本包实现范围内。
