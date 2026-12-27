"""Count grid cell centers inside a quarter circle using integer arithmetic."""

import torch


def count_rows(start, stop, grid, device):
    x = torch.arange(grid, dtype=torch.int64, device=device)
    y = torch.arange(start, stop, dtype=torch.int64, device=device)
    distances = (2 * x + 1).square() + (2 * y[:, None] + 1).square()
    return int(torch.count_nonzero(distances <= (2 * grid) ** 2).item())
