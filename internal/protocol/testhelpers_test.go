package protocol

func writeFileToolCtx() *ToolResponseContext {
	return NewToolResponseContext(&GeminiRequest{
		SystemInstruction: &GeminiContent{Parts: []GeminiPart{{
			Text: "Artifact Directory Path: /home/dev/.gemini/antigravity/brain/conv-1\n",
		}}},
		Tools: []GeminiTool{{FunctionDeclarations: []GeminiFunctionDeclaration{
			{
				Name: "write_file",
				Parameters: objSchema(map[string]any{
					"Path":    map[string]any{"type": "string"},
					"Content": map[string]any{"type": "string"},
				}),
			},
			{
				Name: "call_mcp_tool",
				Parameters: objSchema(map[string]any{
					"Arguments": map[string]any{},
				}),
			},
		}}},
	})
}
