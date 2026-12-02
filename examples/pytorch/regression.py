import torch


x = torch.linspace(-2.0, 2.0, 100)
y = 3.0 * x + 2.0

slope = torch.tensor(0.0, requires_grad=True)
intercept = torch.tensor(0.0, requires_grad=True)
optimizer = torch.optim.SGD([slope, intercept], lr=0.1)
steps = 100

initial_loss = torch.mean((slope * x + intercept - y) ** 2)
print(f"Initial loss: {initial_loss.item():.6f}")

for step in range(steps):
    optimizer.zero_grad()
    predictions = slope * x + intercept
    loss = torch.mean((predictions - y) ** 2)
    loss.backward()
    optimizer.step()

final_loss = torch.mean((slope * x + intercept - y) ** 2)
print(f"Final loss after {steps} steps: {final_loss.item():.6f}")
print(f"Slope: {slope.item():.4f}, intercept: {intercept.item():.4f}")
