package repository

import (
	"errors"
	"net/http"

	"github.com/sashabaranov/go-openai"

	"github.com/thanksloving/starriver"
	"github.com/thanksloving/starriver/helper"
	"github.com/thanksloving/starriver/registry"
)

type (
	chatGPT struct {
		helper.SkeletonWithParameter
	}

	chatGPTParam struct {
		Token    string `json:"token"`
		ApiUrl   string `json:"api_url"`
		Question string `json:"question"`
	}
)

func registerChatGPT() {
	registry.Register("ChatGPT", "ChatGPT",
		func(id string) starriver.Executable {
			return &chatGPT{helper.NewSkeletonWithParameter(id, chatGPTParam{})}

		},
		registry.Input([]starriver.InputParam{
			{
				Key:      "Token",
				Required: true,
				Desc:     "ApiToken",
			},
			{
				Key:      "ApiUrl",
				Required: false,
				Desc:     "ApiUrl, instead of 'https://api.openai.com/v1'",
			},
			{
				Key:      "Question",
				Required: true,
				Desc:     "提问",
			},
		}),
		registry.Output(map[string]starriver.OutputValue{
			"Answer": {
				Desc: "执行结果",
			},
		}),
	)
}
func (c *chatGPT) Execute(dataContext starriver.DataContext, param interface{}) starriver.Response {
	cp := param.(*chatGPTParam)
	if cp.Token == "" || cp.Question == "" {
		return helper.NewErrorResponse(starriver.Permanent(errors.New("ChatGPT requires Token and Question")))
	}
	config := openai.DefaultConfig(cp.Token)
	if cp.ApiUrl != "" {
		config.BaseURL = cp.ApiUrl
	}
	client := openai.NewClientWithConfig(config)
	req := openai.ChatCompletionRequest{
		Model: openai.GPT3Dot5Turbo,
		Messages: []openai.ChatCompletionMessage{
			{
				Content: cp.Question,
				Role:    "user",
			},
		},
	}
	resp, err := client.CreateChatCompletion(dataContext, req)
	if err != nil {
		return helper.NewErrorResponse(classifyChatError(err))
	}
	if len(resp.Choices) == 0 {
		return helper.NewErrorResponse(errors.New("ChatGPT returned no choices"))
	}
	return helper.NewSuccessDataResponse(map[string]interface{}{
		"Answer": resp.Choices[0].Message.Content,
	})

}

// Interpret both structured API failures and plain HTTP gateway responses.
// The workflow still has to opt into retrying the request.
func classifyChatError(err error) error {
	var api *openai.APIError
	var request *openai.RequestError
	var status int
	switch {
	case errors.As(err, &api):
		status = api.HTTPStatusCode
	case errors.As(err, &request):
		status = request.HTTPStatusCode
	default:
		return err
	}
	switch status {
	case http.StatusRequestTimeout, http.StatusTooManyRequests, http.StatusInternalServerError,
		http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return starriver.Transient(err)
	default:
		return starriver.Permanent(err)
	}
}
