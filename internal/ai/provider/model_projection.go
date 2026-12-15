package provider

// Tool results and errors are written in English, the source language, so the model reads them as they are. A
// result may carry its own model text, which replaces the text shown to the user.
func projectModelResult(view modelResultView) string {
	if view.ModelText != "" {
		return view.ModelText
	}
	return view.Text
}

func projectMachineText(text string) string {
	return text
}
