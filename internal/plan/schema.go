package plan

func Schema() string { return schema }

const schema = `{"$schema":"http://json-schema.org/draft-07/schema#","type":"object","properties":{
"goal":{"type":"string"},
"questions":{"type":"array","items":{"type":"object","properties":{"ref":{"type":["string","null"]},"text":{"type":"string"},"assumption":{"type":"string"}},"required":["ref","text","assumption"],"additionalProperties":false}},
"decisions":{"type":"array","items":{"$ref":"#/definitions/item"}},
"steps":{"type":"array","items":{"type":"object","properties":{"ref":{"type":["string","null"]},"repo":{"type":"string"},"change":{"type":"string","enum":["modify","add"]},"text":{"type":"string"},"new_files":{"type":"array","items":{"type":"string"}},"evidence":{"type":"array","items":{"type":"object","properties":{"file":{"type":"string"},"start":{"type":"integer"},"end":{"type":"integer"},"focus_start":{"type":"integer"},"focus_end":{"type":"integer"},"focus_text":{"type":"string"},"reason":{"type":"string"}},"required":["file","start","end","focus_start","focus_end","focus_text","reason"],"additionalProperties":false}}},"required":["ref","repo","change","text","new_files","evidence"],"additionalProperties":false},"minItems":1},
"api_db":{"type":"array","items":{"$ref":"#/definitions/item"}},
"tests":{"type":"array","items":{"type":"object","properties":{"ref":{"type":["string","null"]},"repo":{"type":"string"},"step":{"type":["integer","null"]},"text":{"type":"string"}},"required":["ref","repo","step","text"],"additionalProperties":false}},
"out_of_scope":{"type":"array","items":{"$ref":"#/definitions/item"}},
"behavior":{"type":"array","items":{"type":"object","properties":{"ref":{"type":["string","null"]},"repo":{"type":"string"},"capability":{"type":"string"},"purpose":{"type":["string","null"]},"operation":{"type":"string","enum":["added","modified","removed"]},"name":{"type":"string"},"text":{"type":["string","null"]},"reason":{"type":["string","null"]},"migration":{"type":["string","null"]},"scenarios":{"type":"array","items":{"type":"object","properties":{"name":{"type":"string"},"when":{"type":"string"},"then":{"type":"string"}},"required":["name","when","then"],"additionalProperties":false}}},"required":["ref","repo","capability","purpose","operation","name","text","reason","migration","scenarios"],"additionalProperties":false}}
},"required":["goal","questions","decisions","steps","api_db","tests","out_of_scope","behavior"],"additionalProperties":false,"definitions":{"item":{"type":"object","properties":{"ref":{"type":["string","null"]},"text":{"type":"string"}},"required":["ref","text"],"additionalProperties":false}}}`
